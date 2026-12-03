package catalog

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"strconv"

	"github.com/MisaKokoro/image-mirror/internal/accesslog"
	"github.com/opencontainers/go-digest"
)

type Blob struct {
	repo      *Repository
	digest    digest.Digest
	keyPrefix string
	size      int64
	source    string
	remote    RangeReader // Reused if the size was obtained from the origin.
}

func (r *Repository) OpenBlob(ctx context.Context, d digest.Digest, source string) (*Blob, error) {
	root := "blob/" + d.String() + "/"
	b := &Blob{repo: r, digest: d, keyPrefix: root + "chunks/" + strconv.FormatInt(r.chunkSize, 10) + "/", source: source}
	size, err := r.info.size(ctx, d, r.loadBlobSize)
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
	b.size = size
	return b, nil
}

func (b *Blob) Size() int64 { return b.size }

// ReadRange yields [start,end) in cache-block order. Each iteration loads at
// most one block. Concurrent reads have independent origin clients and cursors.
func (b *Blob) ReadRange(ctx context.Context, start, end int64) iter.Seq2[[]byte, error] {
	return func(yield func([]byte, error) bool) {
		if start < 0 || end < start || end > b.size {
			yield(nil, fmt.Errorf("invalid range [%d,%d) for %s", start, end, b.digest))
			return
		}
		chunkSize := b.repo.chunkSize
		upstream := b.remote
		for pos := start; pos < end; {
			if err := ctx.Err(); err != nil {
				yield(nil, err)
				return
			}
			index := pos / chunkSize
			base := index * chunkSize
			length := min(chunkSize, b.size-base)
			next := min(end, base+length)
			key := b.keyPrefix + strconv.FormatInt(index, 10)
			data, err := b.repo.get(ctx, key)
			if err == nil {
				if int64(len(data)) != length {
					err = fmt.Errorf("expected %d bytes, got %d", length, len(data))
				} else {
					data = data[pos-base : next-base]
				}
			}
			if errors.Is(err, fs.ErrNotExist) && b.repo.openOrigin != nil && ctx.Err() == nil {
				logger := accesslog.Origin(ctx, "chunk_missing", b.source, LayoutRoot+key, fmt.Sprintf("bytes=%d-%d", pos, next-1))
				logger.Info("origin_start")
				data, upstream, err = b.readOrigin(ctx, upstream, pos, next)
				if err != nil {
					logger.Error(nil, "origin_result", "result", "error")
				} else {
					logger.Info("origin_result", "result", "ok", "bytes", len(data))
				}
			}
			if err != nil {
				yield(nil, fmt.Errorf("read %s chunk %d: %w", b.digest, index, err))
				return
			}
			if !yield(data, nil) {
				return
			}
			pos = next
		}
	}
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
