package registryhttp

import (
	"errors"
	"io/fs"
	"net/http"
	"strconv"

	"github.com/distribution/reference"
	"github.com/opencontainers/go-digest"

	"k8s.io/klog/v2"
)

func (h *Handler) manifest(w http.ResponseWriter, r *http.Request, named reference.Named, ref string) {
	d, err := digest.Parse(ref)
	if err != nil {
		tagged, err := reference.WithTag(named, ref)
		if err != nil {
			fail(w, r, 400, "TAG_INVALID")
			return
		}
		d, err = h.repo.ResolveTag(r.Context(), tagged.String())
		if err != nil {
			manifestUnavailable(w, r, err)
			return
		}
	}
	manifest, err := h.repo.Manifest(r.Context(), d)
	if err != nil {
		manifestUnavailable(w, r, err)
		return
	}
	w.Header().Set("Content-Type", manifest.MediaType)
	w.Header().Set("Content-Length", strconv.Itoa(len(manifest.Data)))
	w.Header().Set("Docker-Content-Digest", d.String())
	if r.Method == "GET" {
		_, _ = w.Write(manifest.Data)
	}
}

// An unavailable manifest must let the resolver try the original registry.
func manifestUnavailable(w http.ResponseWriter, r *http.Request, err error) {
	if !errors.Is(err, fs.ErrNotExist) {
		klog.FromContext(r.Context()).Error(err, "manifest_read_failed", "path", r.URL.Path)
	}
	fail(w, r, http.StatusNotFound, "MANIFEST_UNKNOWN")
}
