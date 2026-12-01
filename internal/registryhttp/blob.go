package registryhttp

import (
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/opencontainers/go-digest"
)

func (h *Handler) blob(w http.ResponseWriter, r *http.Request, d digest.Digest, repository string) {
	blob, err := h.repo.OpenBlob(r.Context(), d, repository)
	if err != nil {
		readError(w, r, err, "BLOB_UNKNOWN")
		return
	}
	rangeHeader := strings.Join(r.Header.Values("Range"), ",")
	span, err := parseRange(rangeHeader, blob.Size())
	if err != nil {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", blob.Size()))
		fail(w, r, http.StatusRequestedRangeNotSatisfiable, "RANGE_INVALID")
		return
	}
	if r.Method == http.MethodHead || span.start == span.end {
		writeBlobHeaders(w, d, span, blob.Size(), rangeHeader != "")
		return
	}

	pos := span.start
	for chunk, err := range blob.ReadRange(r.Context(), span.start, span.end) {
		if err != nil {
			log.Printf("read blob %s failed at offset %d in [%d,%d): %v", d, pos, span.start, span.end, err)
			if pos != span.start {
				// An incomplete body must fail at the client.
				panic(http.ErrAbortHandler)
			}
			fail(w, r, http.StatusServiceUnavailable, "UNAVAILABLE")
			return
		}
		if pos == span.start {
			writeBlobHeaders(w, d, span, blob.Size(), rangeHeader != "")
		}
		if _, err := w.Write(chunk); err != nil {
			return
		}
		pos += int64(len(chunk))
	}
}

func writeBlobHeaders(w http.ResponseWriter, d digest.Digest, span interval, size int64, partial bool) {
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Docker-Content-Digest", d.String())
	w.Header().Set("Content-Length", strconv.FormatInt(span.end-span.start, 10))
	if partial {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", span.start, span.end-1, size))
		w.WriteHeader(http.StatusPartialContent)
		return
	}
	w.WriteHeader(http.StatusOK)
}
