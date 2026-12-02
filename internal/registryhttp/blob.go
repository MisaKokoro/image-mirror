package registryhttp

import (
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/MisaKokoro/image-mirror/internal/catalog"
	"github.com/opencontainers/go-digest"
)

func (h *Handler) blob(w http.ResponseWriter, r *http.Request, d digest.Digest, source catalog.BlobSource) {
	blob, err := h.repo.OpenBlob(r.Context(), d, source)
	if err != nil {
		readError(w, r, err, "BLOB_UNKNOWN")
		return
	}
	span, partial, ok := requestedSpan(w, r, blob.Size())
	if !ok {
		return
	}
	if r.Method == http.MethodHead || span.start == span.end {
		writeBlobHeaders(w, d, span, blob.Size(), partial)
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
			writeBlobHeaders(w, d, span, blob.Size(), partial)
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

func requestedSpan(w http.ResponseWriter, r *http.Request, size int64) (interval, bool, bool) {
	header := strings.Join(r.Header.Values("Range"), ",")
	span, err := parseRange(header, size)
	if err != nil {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", size))
		fail(w, r, http.StatusRequestedRangeNotSatisfiable, "RANGE_INVALID")
	}
	return span, header != "", err == nil
}

func (h *Handler) metadata(w http.ResponseWriter, r *http.Request, d digest.Digest) {
	var data []byte
	var size int64
	var err error
	if r.Method == http.MethodHead {
		size, err = h.repo.MetadataSize(r.Context(), d)
	} else {
		// Bound resident full objects, including while writing to a slow client.
		select {
		case h.metaSlot <- struct{}{}:
			defer func() { <-h.metaSlot }()
		case <-r.Context().Done():
			return
		}
		data, err = h.repo.Metadata(r.Context(), d)
		size = int64(len(data))
	}
	if err != nil {
		readError(w, r, err, "BLOB_UNKNOWN")
		return
	}
	span, partial, ok := requestedSpan(w, r, size)
	if !ok {
		return
	}
	writeBlobHeaders(w, d, span, size, partial)
	if r.Method == http.MethodGet {
		_, _ = w.Write(data[span.start:span.end])
	}
}
