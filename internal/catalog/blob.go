package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"net/url"
	"strconv"
	"strings"

	"github.com/opencontainers/go-digest"
)

type Blob struct {
	repo         *Repository
	digest       digest.Digest
	keyPrefix    string
	size         int64
	repository   string
	legacyOrigin string
}

func (r *Repository) OpenBlob(ctx context.Context, d digest.Digest, repository string) (*Blob, error) {
	root := "blob/" + d.String() + "/"
	raw, err := r.get(ctx, root+"info")
	if err != nil {
		return nil, err
	}
	var info struct {
		Size      *int64 `json:"size"`
		ChunkSize *int64 `json:"chunkSize"`
		Origin    string `json:"origin"`
	}
	if err := json.Unmarshal(raw, &info); err != nil {
		return nil, fmt.Errorf("decode blob %s: %w", d, err)
	}
	if info.Size == nil || *info.Size < 0 {
		return nil, fmt.Errorf("invalid blob dimensions for %s", d)
	}
	if info.ChunkSize != nil && *info.ChunkSize != r.chunkSize {
		return nil, fmt.Errorf("blob %s has chunkSize=%d, image-mirror configured with --chunksize=%d", d, *info.ChunkSize, r.chunkSize)
	}
	return &Blob{repo: r, digest: d, keyPrefix: root + "chunks/", size: *info.Size, repository: repository, legacyOrigin: info.Origin}, nil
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
		var upstream RangeReader
		for pos := start; pos < end; {
			if err := ctx.Err(); err != nil {
				yield(nil, err)
				return
			}
			index := pos / chunkSize
			base := index * chunkSize
			length := min(chunkSize, b.size-base)
			next := min(end, base+length)
			data, err := b.repo.get(ctx, b.keyPrefix+strconv.FormatInt(index, 10))
			if err == nil && int64(len(data)) != length {
				err = fmt.Errorf("expected %d bytes, got %d", length, len(data))
			}
			if err == nil {
				data = data[pos-base : next-base]
			} else if b.repo.openOrigin != nil && ctx.Err() == nil {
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
		origin, err := b.originURL(ctx)
		if err != nil {
			return nil, nil, err
		}
		client, err = b.repo.openOrigin(ctx, origin, b.digest)
		if err != nil {
			return nil, nil, err
		}
	}
	data, err := client.ReadRange(ctx, start, end, b.size)
	return data, client, err
}

// originURL runs only on a cache miss. A repository-specific preheat record
// permits fallback for this original blob; generated metadata has no record.
func (b *Blob) originURL(ctx context.Context) (string, error) {
	if b.repository != "" {
		raw, err := b.repo.get(ctx, "origin/"+b.repository+"/"+b.digest.String())
		if err == nil {
			switch string(raw) {
			case "http", "https":
				return string(raw) + "://" + b.repository, nil
			}
			return "", fmt.Errorf("invalid origin scheme for %s", b.repository)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
	}
	if b.legacyOrigin != "" {
		// A digest-only redirect alias has no registry path. Its stored origin is trusted.
		if b.repository == "" {
			return b.legacyOrigin, nil
		}
		u, err := url.Parse(b.legacyOrigin)
		if err == nil {
			named, err := ParseRepository(u.Host, strings.TrimPrefix(u.Path, "/"))
			if err == nil && named.Name() == b.repository {
				return b.legacyOrigin, nil
			}
		}
	}
	return "", fmt.Errorf("no preheated origin for %s in %s", b.digest, b.repository)
}
