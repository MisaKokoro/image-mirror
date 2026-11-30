package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"strconv"

	"github.com/MisaKokoro/image-mirror/internal/objectstore"
	"github.com/opencontainers/go-digest"
)

type Blob struct {
	repo            *Repository
	digest          digest.Digest
	keyPrefix       string
	size, chunkSize int64
	origin          string
}

func (r *Repository) OpenBlob(ctx context.Context, d digest.Digest) (*Blob, error) {
	root := "blob/" + d.String() + "/"
	raw, err := r.get(ctx, root+"info")
	if err != nil {
		return nil, err
	}
	var info struct {
		Size      *int64 `json:"size"`
		ChunkSize int64  `json:"chunkSize"`
		Origin    string `json:"origin"`
	}
	if err := json.Unmarshal(raw, &info); err != nil {
		return nil, fmt.Errorf("decode blob %s: %w", d, err)
	}
	if info.Size == nil || *info.Size < 0 || info.ChunkSize <= 0 || info.ChunkSize > objectstore.MaxObjectSize {
		return nil, fmt.Errorf("invalid blob dimensions for %s", d)
	}
	return &Blob{repo: r, digest: d, keyPrefix: root + "chunks/", size: *info.Size, chunkSize: info.ChunkSize, origin: info.Origin}, nil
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
		var upstream RangeReader
		for pos := start; pos < end; {
			if err := ctx.Err(); err != nil {
				yield(nil, err)
				return
			}
			index := pos / b.chunkSize
			base := index * b.chunkSize
			length := min(b.chunkSize, b.size-base)
			next := min(end, base+length)
			data, err := b.repo.get(ctx, b.keyPrefix+strconv.FormatInt(index, 10))
			if err == nil && int64(len(data)) != length {
				err = fmt.Errorf("expected %d bytes, got %d", length, len(data))
			}
			if err == nil {
				data = data[pos-base : next-base]
			} else if b.origin != "" && b.repo.openOrigin != nil && ctx.Err() == nil {
				data, upstream, err = b.readOrigin(ctx, upstream, pos, next)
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
		client, err = b.repo.openOrigin(ctx, b.origin, b.digest)
		if err != nil {
			return nil, nil, err
		}
	}
	data, err := client.ReadRange(ctx, start, end, b.size)
	return data, client, err
}
