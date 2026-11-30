package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/distribution/reference"
	"github.com/opencontainers/go-digest"
)

const maxObject = 16 << 20

type store interface {
	Get(context.Context, string) ([]byte, error)
}
type mirror struct {
	store                   store
	prefix, defaultRegistry string
	timeout                 time.Duration
}

func (m mirror) get(ctx context.Context, key string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, m.timeout)
	defer cancel()
	return m.store.Get(ctx, m.prefix+key)
}

func (m mirror) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Docker-Distribution-API-Version", "registry/2.0")
	if r.Method != "GET" && r.Method != "HEAD" {
		w.Header().Set("Allow", "GET, HEAD")
		fail(w, r, 405, "UNSUPPORTED")
		return
	}
	path := r.URL.Path
	if path == "/v2/" {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", "2")
		if r.Method == "GET" {
			_, _ = w.Write([]byte("{}"))
		}
		return
	}
	ns := r.URL.Query().Get("ns")
	if ns == "" {
		ns = m.defaultRegistry
	}
	inner := strings.TrimPrefix(r.URL.EscapedPath(), "/")
	wrapped := strings.HasPrefix(inner, "https://") || strings.HasPrefix(inner, "http://")
	if wrapped {
		u, err := url.Parse(inner)
		if err != nil || u.User != nil || u.Host == "" {
			fail(w, r, 400, "NAME_INVALID")
			return
		}
		ns, path = u.Host, u.Path
		if !strings.HasPrefix(path, "/v2/") {
			// Preheaters can register stable object-storage paths for opaque redirect URLs.
			alias := digest.FromString(u.Scheme + "://" + u.Host + u.EscapedPath())
			data, err := m.get(r.Context(), "url/"+alias.String())
			if err != nil {
				m.readError(w, r, err, "BLOB_UNKNOWN")
				return
			}
			d, err := digest.Parse(string(data))
			if err != nil {
				m.readError(w, r, fmt.Errorf("invalid URL mapping"), "BLOB_UNKNOWN")
				return
			}
			m.blob(w, r, d)
			return
		}
	}
	rest, ok := strings.CutPrefix(path, "/v2/")
	if !ok {
		fail(w, r, 404, "NAME_UNKNOWN")
		return
	}
	repoAndKind, ref, ok := cutLast(rest)
	repo, kind, hasRepo := cutLast(repoAndKind)
	if !ok || !hasRepo || (kind != "manifests" && kind != "blobs") || (wrapped && kind != "blobs") {
		fail(w, r, 404, "NAME_UNKNOWN")
		return
	}
	if ns == "registry-1.docker.io" || ns == "index.docker.io" {
		ns = "docker.io"
	}
	if ns == "docker.io" && !strings.Contains(repo, "/") {
		repo = "library/" + repo
	}
	parsed, err := reference.Parse(ns + "/" + repo)
	named, isNamed := parsed.(reference.Named)
	if err != nil || !isNamed || !reference.IsNameOnly(named) || reference.Domain(named) != ns || strings.Contains(ns, "/") {
		fail(w, r, 400, "NAME_INVALID")
		return
	}
	if kind == "blobs" {
		d, err := digest.Parse(ref)
		if err != nil {
			fail(w, r, 400, "DIGEST_INVALID")
			return
		}
		m.blob(w, r, d)
		return
	}
	m.manifest(w, r, named, ref)
}

func (m mirror) manifest(w http.ResponseWriter, r *http.Request, named reference.Named, ref string) {
	d, err := digest.Parse(ref)
	if err != nil {
		tagged, err := reference.WithTag(named, ref)
		if err != nil {
			fail(w, r, 400, "TAG_INVALID")
			return
		}
		data, err := m.get(r.Context(), "ref/"+tagged.String())
		if err != nil {
			m.readError(w, r, err, "MANIFEST_UNKNOWN")
			return
		}
		d, err = digest.Parse(string(data))
		if err != nil {
			m.readError(w, r, fmt.Errorf("invalid ref mapping"), "MANIFEST_UNKNOWN")
			return
		}
	}
	data, err := m.get(r.Context(), "manifest/"+d.String())
	if err != nil {
		m.readError(w, r, err, "MANIFEST_UNKNOWN")
		return
	}
	var header struct {
		MediaType string
		Manifests json.RawMessage
	}
	if d.Algorithm().FromBytes(data) != d || json.Unmarshal(data, &header) != nil {
		m.readError(w, r, fmt.Errorf("corrupt manifest"), "MANIFEST_UNKNOWN")
		return
	}
	if header.MediaType == "" {
		header.MediaType = "application/vnd.oci.image.manifest.v1+json"
		if header.Manifests != nil {
			header.MediaType = "application/vnd.oci.image.index.v1+json"
		}
	}
	w.Header().Set("Content-Type", header.MediaType)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("Docker-Content-Digest", d.String())
	if r.Method == "GET" {
		_, _ = w.Write(data)
	}
}

func cutLast(path string) (string, string, bool) {
	i := strings.LastIndexByte(path, '/')
	if i < 0 {
		return "", "", false
	}
	return path[:i], path[i+1:], true
}
func fail(w http.ResponseWriter, r *http.Request, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if r.Method != "HEAD" {
		_ = json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]string{{"code": code, "message": http.StatusText(status)}}})
	}
}
func (m mirror) readError(w http.ResponseWriter, r *http.Request, err error, missing string) {
	if errors.Is(err, fs.ErrNotExist) {
		fail(w, r, 404, missing)
		return
	}
	log.Printf("object read failed: %v", err)
	fail(w, r, 503, "UNAVAILABLE")
}
