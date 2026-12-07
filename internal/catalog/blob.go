package catalog

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"strconv"

	"github.com/MisaKokoro/image-mirror/internal/accesslog"
	"github.com/MisaKokoro/image-mirror/internal/objectstore"
	"github.com/opencontainers/go-digest"
)

type Blob struct {
	repo   *Repository
	digest digest.Digest
	legacy bool
	size   int64
	source string
	remote RangeReader // Reused if the size was obtained from the origin.
}

func layerKey(d digest.Digest) string { return "blob/" + d.String() + "/data" }

func (r *Repository) OpenBlob(ctx context.Context, d digest.Digest, source string) (*Blob, error) {
	root := "blob/" + d.String() + "/"
	b := &Blob{repo: r, digest: d, source: source}
	layout, err := r.info.layout(ctx, d, r.loadLayout)
	if errors.Is(err, fs.ErrNotExist) && r.openOrigin != nil {
		// The request identifies the origin even if the cached size is missing.
		ctx, cancel := context.WithTimeout(ctx, r.timeout)
		defer cancel()
		logger := accesslog.Origin(ctx, "info_missing", source, LayoutRoot+root+"info", "")
		logger.Info("origin_start")
		b.remote, err = b.openSource(ctx)
		if err == nil {
			b.size, err = b.remote.Size(ctx)
		}
		if err != nil {
			logger.Error(nil, "origin_result", "result", "error")
			return nil, err
		}
		logger.Info("origin_result", "result", "ok", "size", b.size)
		return b, nil
	}
	if err != nil {
		return nil, err
	}
	b.size, b.legacy = layout.size, layout.legacy
	return b, nil
}

func (b *Blob) Size() int64 { return b.size }

// ReadRange yields [start,end) in bounded windows. Each invocation has its own
// origin reader, which can be reused for the remainder of an evicted layer.
func (b *Blob) ReadRange(ctx context.Context, start, end int64) iter.Seq2[[]byte, error] {
	return func(yield func([]byte, error) bool) {
		if start < 0 || end < start || end > b.size {
			yield(nil, fmt.Errorf("invalid range [%d,%d) for %s", start, end, b.digest))
			return
		}
		upstream := b.remote
		for pos := start; pos < end; {
			if err := ctx.Err(); err != nil {
				yield(nil, err)
				return
			}
			next := pos + min(objectstore.MaxChunkSize, end-pos)
			key := layerKey(b.digest)
			reason := "layer_missing"
			var data []byte
			var err error
			switch {
			case upstream != nil && !b.legacy:
				// A single missing object covers every remaining window of this layer.
				err = fs.ErrNotExist
			case b.legacy:
				reason = "chunk_missing"
				data, key, next, err = b.readLegacy(ctx, pos, end)
			default:
				data, err = b.repo.getRange(ctx, key, pos, next-pos)
			}
			if errors.Is(err, fs.ErrNotExist) && b.repo.openOrigin != nil && ctx.Err() == nil {
				logger := accesslog.Origin(ctx, reason, b.source, LayoutRoot+key, fmt.Sprintf("bytes=%d-%d", pos, next-1))
				logger.Info("origin_start")
				data, upstream, err = b.readOrigin(ctx, upstream, pos, next)
				if err != nil {
					logger.Error(nil, "origin_result", "result", "error")
				} else {
					logger.Info("origin_result", "result", "ok", "bytes", len(data))
				}
			}
			if err != nil {
				yield(nil, fmt.Errorf("read %s at %d: %w", b.digest, pos, err))
				return
			}
			if !yield(data, nil) {
				return
			}
			pos = next
		}
	}
}

// Legacy chunks are stored by aligned block index and must be read in full.
func (b *Blob) readLegacy(ctx context.Context, pos, end int64) ([]byte, string, int64, error) {
	block := b.repo.legacyChunkSize
	index := pos / block
	base := index * block
	length := min(block, b.size-base)
	next := min(end, base+length)
	key := "blob/" + b.digest.String() + "/chunks/" + strconv.FormatInt(block, 10) + "/" + strconv.FormatInt(index, 10)
	data, err := b.repo.get(ctx, key)
	if err != nil {
		return nil, key, next, err
	}
	if int64(len(data)) != length {
		return nil, key, next, fmt.Errorf("expected %d bytes, got %d", length, len(data))
	}
	return data[pos-base : next-base], key, next, nil
}

func (b *Blob) readOrigin(ctx context.Context, client RangeReader, start, end int64) ([]byte, RangeReader, error) {
	ctx, cancel := context.WithTimeout(ctx, b.repo.timeout)
	defer cancel()
	if client == nil {
		var err error
		client, err = b.openSource(ctx)
		if err != nil {
			return nil, nil, err
		}
	}
	data, err := client.ReadRange(ctx, start, end, b.size)
	return data, client, err
}

func (b *Blob) openSource(ctx context.Context) (RangeReader, error) {
	return b.repo.openOrigin(ctx, b.source, b.digest)
}
