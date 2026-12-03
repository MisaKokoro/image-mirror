// Package registryhttp serves Registry V2 pull requests and OverlayBD accelerator URLs.
package registryhttp

import (
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"strings"

	"github.com/MisaKokoro/image-mirror/internal/accesslog"
	"github.com/MisaKokoro/image-mirror/internal/catalog"
	"github.com/opencontainers/go-digest"
)

type Handler struct {
	repo      *catalog.Repository
	downloads *http.Client
}

func New(repo *catalog.Repository, downloads *http.Client) *Handler {
	return &Handler{repo: repo, downloads: downloads}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Docker-Distribution-API-Version", "registry/2.0")
	if r.Method != "GET" && r.Method != "HEAD" {
		w.Header().Set("Allow", "GET, HEAD")
		fail(w, r, 405, "UNSUPPORTED")
		return
	}
	if r.URL.Path == "/v2/" {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", "2")
		if r.Method == "GET" {
			_, _ = w.Write([]byte("{}"))
		}
		return
	}
	inner, ok := strings.CutPrefix(r.URL.EscapedPath(), "/accelerator/")
	if ok && (strings.HasPrefix(inner, "https://") || strings.HasPrefix(inner, "http://")) {
		h.serveAccelerator(w, accesslog.WithRequest(r, "overlaybd"), inner)
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/v2/") {
		fail(w, r, 404, "NAME_UNKNOWN")
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	namespaces := query["ns"]
	if err != nil || len(namespaces) != 1 || namespaces[0] == "" {
		fail(w, r, 400, "NAME_INVALID")
		return
	}
	h.serveRegistry(w, accesslog.WithRequest(r, "docker"), namespaces[0], r.URL.Path, "")
}

func (h *Handler) serveAccelerator(w http.ResponseWriter, r *http.Request, inner string) {
	u, err := url.Parse(inner)
	if err != nil || u.User != nil || u.Host == "" {
		fail(w, r, 400, "NAME_INVALID")
		return
	}
	stableURL := u.String()
	u.RawQuery, u.ForceQuery = r.URL.RawQuery, r.URL.ForceQuery
	target := u.String()
	if strings.HasPrefix(u.Path, "/v2/") {
		before, _, _ := cutLast(u.Path)
		if strings.HasSuffix(before, "/blobs") {
			h.serveRegistry(w, r, u.Host, u.Path, target)
			return
		}
	}
	if d := redirectedBlobDigest(u); d != "" {
		h.blob(w, r, d, target)
		return
	}
	d, err := h.repo.ResolveBlobURL(r.Context(), stableURL)
	if errors.Is(err, fs.ErrNotExist) && h.downloads != nil {
		h.forwardDownload(w, r, target, catalog.LayoutRoot+catalog.BlobURLKey(stableURL))
		return
	}
	if err != nil {
		readError(w, r, err, "BLOB_UNKNOWN")
		return
	}
	h.blob(w, r, d, target)
}

// Recognize only CDN object layouts where the path identifies the layer content.
func redirectedBlobDigest(u *url.URL) digest.Digest {
	if u.Scheme != "https" {
		return ""
	}
	path := u.EscapedPath()
	var ref string
	switch strings.ToLower(strings.TrimSuffix(u.Host, ":443")) {
	case "cdn.registry.k8s.io":
		var ok bool
		ref, ok = strings.CutPrefix(path, "/containers/images/")
		if !ok {
			return ""
		}
	case "production.cloudfront.docker.com":
		object, ok := strings.CutPrefix(path, "/registry-v2/docker/registry/v2/blobs/sha256/")
		if !ok {
			return ""
		}
		shard, rest, _ := strings.Cut(object, "/")
		hex, ok := strings.CutSuffix(rest, "/data")
		if !ok || len(shard) != 2 || !strings.HasPrefix(hex, shard) {
			return ""
		}
		ref = "sha256:" + hex
	default:
		return ""
	}
	d, err := digest.Parse(ref)
	if err != nil || d.Algorithm() != digest.SHA256 {
		return ""
	}
	return d
}

func (h *Handler) serveRegistry(w http.ResponseWriter, r *http.Request, ns, path string, target string) {
	rest, ok := strings.CutPrefix(path, "/v2/")
	if !ok {
		fail(w, r, 404, "NAME_UNKNOWN")
		return
	}
	repoAndKind, ref, ok := cutLast(rest)
	repo, kind, hasRepo := cutLast(repoAndKind)
	if !ok || !hasRepo || (kind != "manifests" && kind != "blobs") || (target != "" && kind != "blobs") {
		fail(w, r, 404, "NAME_UNKNOWN")
		return
	}
	named, err := catalog.ParseRepository(ns, repo)
	if err != nil {
		fail(w, r, 400, "NAME_INVALID")
		return
	}
	if kind == "blobs" {
		d, err := digest.Parse(ref)
		if err != nil {
			fail(w, r, 400, "DIGEST_INVALID")
			return
		}
		if target == "" {
			h.metadata(w, r, d)
		} else {
			h.blob(w, r, d, target)
		}
		return
	}
	h.manifest(w, r, named, ref)
}

func cutLast(path string) (string, string, bool) {
	i := strings.LastIndexByte(path, '/')
	if i < 0 {
		return "", "", false
	}
	return path[:i], path[i+1:], true
}
