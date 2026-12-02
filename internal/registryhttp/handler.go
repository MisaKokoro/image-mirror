// Package registryhttp serves Registry V2 pull requests and OverlayBD accelerator URLs.
package registryhttp

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/MisaKokoro/image-mirror/internal/catalog"
	"github.com/opencontainers/go-digest"
)

type Handler struct {
	repo     *catalog.Repository
	metaSlot chan struct{}
}

func New(repo *catalog.Repository) *Handler {
	return &Handler{repo: repo, metaSlot: make(chan struct{}, 1)}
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
		h.serveAccelerator(w, r, inner)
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
	h.serveRegistry(w, r, namespaces[0], r.URL.Path, "")
}

func (h *Handler) serveAccelerator(w http.ResponseWriter, r *http.Request, inner string) {
	u, err := url.Parse(inner)
	if err != nil || u.User != nil || u.Host == "" {
		fail(w, r, 400, "NAME_INVALID")
		return
	}
	if strings.HasPrefix(u.Path, "/v2/") {
		h.serveRegistry(w, r, u.Host, u.Path, u.Scheme)
		return
	}
	stableURL := u.Scheme + "://" + u.Host + u.EscapedPath()
	if u.Scheme == "https" && (strings.EqualFold(u.Host, "cdn.registry.k8s.io") || strings.EqualFold(u.Host, "cdn.registry.k8s.io:443")) {
		ref, ok := strings.CutPrefix(u.EscapedPath(), "/containers/images/")
		if ok {
			if d, err := digest.Parse(ref); err == nil && d.Algorithm() == digest.SHA256 {
				h.blob(w, r, d, catalog.BlobSource{RedirectURL: stableURL})
				return
			}
		}
	}
	d, repository, err := h.repo.ResolveBlobURL(r.Context(), stableURL)
	if err != nil {
		readError(w, r, err, "BLOB_UNKNOWN")
		return
	}
	h.blob(w, r, d, catalog.BlobSource{RepositoryURL: repository})
}

func (h *Handler) serveRegistry(w http.ResponseWriter, r *http.Request, ns, path string, scheme string) {
	rest, ok := strings.CutPrefix(path, "/v2/")
	if !ok {
		fail(w, r, 404, "NAME_UNKNOWN")
		return
	}
	repoAndKind, ref, ok := cutLast(rest)
	repo, kind, hasRepo := cutLast(repoAndKind)
	if !ok || !hasRepo || (kind != "manifests" && kind != "blobs") || (scheme != "" && kind != "blobs") {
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
		if scheme == "" {
			h.metadata(w, r, d)
		} else {
			h.blob(w, r, d, catalog.BlobSource{RepositoryURL: scheme + "://" + ns + "/" + repo})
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
