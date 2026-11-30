package registryhttp

import (
	"net/http"
	"strconv"

	"github.com/distribution/reference"
	"github.com/opencontainers/go-digest"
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
			readError(w, r, err, "MANIFEST_UNKNOWN")
			return
		}
	}
	manifest, err := h.repo.Manifest(r.Context(), d)
	if err != nil {
		readError(w, r, err, "MANIFEST_UNKNOWN")
		return
	}
	w.Header().Set("Content-Type", manifest.MediaType)
	w.Header().Set("Content-Length", strconv.Itoa(len(manifest.Data)))
	w.Header().Set("Docker-Content-Digest", d.String())
	if r.Method == "GET" {
		_, _ = w.Write(manifest.Data)
	}
}
