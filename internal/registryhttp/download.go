package registryhttp

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/MisaKokoro/image-mirror/internal/upstream"
)

// forwardDownload relays one request for an opaque URL with no registered digest.
func (h *Handler) forwardDownload(w http.ResponseWriter, r *http.Request, target string) {
	req, err := http.NewRequestWithContext(r.Context(), r.Method, target, nil)
	if err != nil {
		fail(w, r, 400, "NAME_INVALID")
		return
	}
	span := strings.Join(r.Header.Values("Range"), ",")
	if span != "" {
		req.Header.Set("Range", span)
	}
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := h.downloads.Do(req)
	if err != nil {
		if errors.Is(err, upstream.ErrOriginDenied) {
			fail(w, r, 404, "BLOB_UNKNOWN")
		} else {
			fail(w, r, 502, "UNAVAILABLE")
		}
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		if resp.StatusCode == 416 {
			w.Header().Set("Content-Range", resp.Header.Get("Content-Range"))
		}
		fail(w, r, resp.StatusCode, "BLOB_UNKNOWN")
		return
	}
	length := resp.ContentLength
	if span != "" {
		cr := resp.Header.Get("Content-Range")
		_, total, _ := strings.Cut(cr, "/")
		size, err := strconv.ParseInt(total, 10, 64)
		wanted, rangeErr := parseRange(span, size)
		if resp.StatusCode != 206 || err != nil || size <= 0 || rangeErr != nil || cr != fmt.Sprintf("bytes %d-%d/%d", wanted.start, wanted.end-1, size) {
			fail(w, r, 502, "UNAVAILABLE")
			return
		}
		length = wanted.end - wanted.start
		if resp.ContentLength >= 0 && length != resp.ContentLength {
			fail(w, r, 502, "UNAVAILABLE")
			return
		}
	} else if resp.StatusCode != 200 {
		fail(w, r, 502, "UNAVAILABLE")
		return
	}
	if enc := resp.Header.Get("Content-Encoding"); enc != "" && enc != "identity" {
		fail(w, r, 502, "UNAVAILABLE")
		return
	}
	for _, key := range []string{"Content-Range", "Accept-Ranges", "Content-Type"} {
		if v := resp.Header.Get(key); v != "" {
			w.Header().Set(key, v)
		}
	}
	if length >= 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(length, 10))
	}
	w.WriteHeader(resp.StatusCode)
	if r.Method == http.MethodGet {
		if length < 0 {
			_, err = io.Copy(w, resp.Body)
		} else {
			_, err = io.CopyN(w, resp.Body, length)
		}
		if err != nil {
			panic(http.ErrAbortHandler)
		}
	}
}
