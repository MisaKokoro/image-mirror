package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/opencontainers/go-digest"
)

// Origin is the preheater's registry repository URL for this exact digest.
// Generated config, filesystem metadata and gzip indices omit Origin.
type blobInfo struct {
	Size      *int64 `json:"size"`
	ChunkSize int64  `json:"chunkSize"`
	Origin    string `json:"origin,omitempty"`
}
type interval struct{ start, end int64 } // half-open

func parseRange(raw string, size int64) (interval, error) {
	if raw == "" {
		return interval{0, size}, nil
	}
	invalid := errors.New("invalid byte range")
	spec, ok := strings.CutPrefix(raw, "bytes=")
	if !ok || size == 0 {
		return interval{}, invalid
	}
	first, last, ok := strings.Cut(spec, "-")
	if !ok {
		return interval{}, invalid
	}
	number := func(s string) (int64, error) {
		if s == "" || strings.Trim(s, "0123456789") != "" {
			return 0, invalid
		}
		return strconv.ParseInt(s, 10, 64)
	}
	if first == "" {
		n, err := number(last)
		if err != nil || n == 0 {
			return interval{}, invalid
		}
		return interval{size - min(n, size), size}, nil
	}
	start, err := number(first)
	if err != nil || start >= size {
		return interval{}, invalid
	}
	if last == "" {
		return interval{start, size}, nil
	}
	end, err := number(last)
	if err != nil || end < start {
		return interval{}, invalid
	}
	return interval{start, min(end, size-1) + 1}, nil
}

func (m mirror) blob(w http.ResponseWriter, r *http.Request, d digest.Digest) {
	root := "blob/" + d.String() + "/"
	raw, err := m.get(r.Context(), root+"info")
	if err != nil {
		m.readError(w, r, err, "BLOB_UNKNOWN")
		return
	}
	var info blobInfo
	if json.Unmarshal(raw, &info) != nil || info.Size == nil || *info.Size < 0 || info.ChunkSize <= 0 || info.ChunkSize > maxObject {
		m.readError(w, r, errors.New("invalid blob info"), "BLOB_UNKNOWN")
		return
	}
	size := *info.Size
	rangeHeader := strings.Join(r.Header.Values("Range"), ",")
	span, err := parseRange(rangeHeader, size)
	if err != nil {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", size))
		fail(w, r, 416, "RANGE_INVALID")
		return
	}
	sendHeaders := func() {
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Docker-Content-Digest", d.String())
		w.Header().Set("Content-Length", strconv.FormatInt(span.end-span.start, 10))
		if rangeHeader != "" {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", span.start, span.end-1, size))
			w.WriteHeader(206)
		} else {
			w.WriteHeader(200)
		}
	}
	if r.Method == "HEAD" || span.start == span.end {
		sendHeaders()
		return
	}
	var upstream *originClient
	for pos := span.start; pos < span.end; {
		index := pos / info.ChunkSize
		base := index * info.ChunkSize
		length := min(info.ChunkSize, size-base)
		end := min(span.end, base+length)
		data, err := m.get(r.Context(), root+"chunks/"+strconv.FormatInt(index, 10))
		if err == nil && int64(len(data)) != length {
			err = fmt.Errorf("chunk %d length mismatch", index)
		}
		if err == nil {
			data = data[pos-base : end-base]
		} else if info.Origin != "" && r.Context().Err() == nil {
			ctx, cancel := context.WithTimeout(r.Context(), m.timeout)
			if upstream == nil {
				upstream, err = newOrigin(ctx, info.Origin, d)
			}
			if upstream != nil {
				data, err = upstream.read(ctx, pos, end, size)
			}
			cancel()
		}
		if err != nil {
			log.Printf("read %s chunk %d failed (%T)", d, index, err)
			if pos != span.start {
				panic(http.ErrAbortHandler)
			} // headers already sent; force a visibly incomplete transfer
			fail(w, r, 503, "UNAVAILABLE")
			return
		}
		if pos == span.start {
			sendHeaders()
		}
		if _, err = w.Write(data); err != nil {
			return
		}
		pos = end
	}
}
