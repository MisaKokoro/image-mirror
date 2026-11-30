// Package registryhttp serves Registry V2 pull requests and OverlayBD accelerator URLs.
package registryhttp

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/MisaKokoro/image-mirror/internal/catalog"
	"github.com/distribution/reference"
	"github.com/opencontainers/go-digest"
)

type Handler struct {
	repo            *catalog.Repository
	defaultRegistry string
}

func New(repo *catalog.Repository, defaultRegistry string) *Handler {
	return &Handler{repo: repo, defaultRegistry: defaultRegistry}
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
	inner := strings.TrimPrefix(r.URL.EscapedPath(), "/")
	if strings.HasPrefix(inner, "https://") || strings.HasPrefix(inner, "http://") {
		h.serveAccelerator(w, r, inner)
		return
	}
	ns := r.URL.Query().Get("ns")
	if ns == "" {
		ns = h.defaultRegistry
	}
	h.serveRegistry(w, r, ns, r.URL.Path, false)
}

func (h *Handler) serveAccelerator(w http.ResponseWriter, r *http.Request, inner string) {
	u, err := url.Parse(inner)
	if err != nil || u.User != nil || u.Host == "" {
		fail(w, r, 400, "NAME_INVALID")
		return
	}
	if strings.HasPrefix(u.Path, "/v2/") {
		h.serveRegistry(w, r, u.Host, u.Path, true)
		return
	}
	d, err := h.repo.ResolveBlobURL(r.Context(), u.Scheme+"://"+u.Host+u.EscapedPath())
	if err != nil {
		readError(w, r, err, "BLOB_UNKNOWN")
		return
	}
	h.blob(w, r, d)
}

func (h *Handler) serveRegistry(w http.ResponseWriter, r *http.Request, ns, path string, blobOnly bool) {
	rest, ok := strings.CutPrefix(path, "/v2/")
	if !ok {
		fail(w, r, 404, "NAME_UNKNOWN")
		return
	}
	repoAndKind, ref, ok := cutLast(rest)
	repo, kind, hasRepo := cutLast(repoAndKind)
	if !ok || !hasRepo || (kind != "manifests" && kind != "blobs") || (blobOnly && kind != "blobs") {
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
		h.blob(w, r, d)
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
