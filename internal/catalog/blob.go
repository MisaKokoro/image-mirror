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
	storedOrigin string
	remote       RangeReader // Set when no cached layout is available.
}

func (r *Repository) OpenBlob(ctx context.Context, d digest.Digest, repository string) (*Blob, error) {
	root := "blob/" + d.String() + "/"
	b := &Blob{repo: r, digest: d, keyPrefix: root + "chunks/", repository: repository}
	raw, err := r.get(ctx, root+"info")
	if errors.Is(err, fs.ErrNotExist) && r.openOrigin != nil {
		// With no local dimensions, even surviving chunks could use an old layout.
		// Only a registered original layer can supply the missing bytes and size.
		ctx, cancel := context.WithTimeout(ctx, r.timeout)
		defer cancel()
		b.remote, err = b.openSource(ctx)
		if err != nil {
			return nil, err
		}
		b.size, err = b.remote.Size(ctx)
		if err != nil {
			return nil, err
		}
		return b, nil
	}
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
	b.size, b.storedOrigin = *info.Size, info.Origin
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
			var data []byte
			var err error
			if b.remote == nil {
				data, err = b.repo.get(ctx, b.keyPrefix+strconv.FormatInt(index, 10))
				if err == nil {
					if int64(len(data)) != length {
						err = fmt.Errorf("expected %d bytes, got %d", length, len(data))
					} else {
						data = data[pos-base : next-base]
					}
				}
			}
			if b.remote != nil || (errors.Is(err, fs.ErrNotExist) && b.repo.openOrigin != nil && ctx.Err() == nil) {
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
		client, err = b.openSource(ctx)
		if err != nil {
			return nil, nil, err
		}
	}
	data, err := client.ReadRange(ctx, start, end, b.size)
	return data, client, err
}

// The digest alone does not identify a turboOCI metadata blob versus a source layer.
func (b *Blob) openSource(ctx context.Context) (RangeReader, error) {
	if b.storedOrigin != "" {
		// A registered digest-only redirect inherits its preheated source URL.
		if b.repository == "" {
			return b.repo.openOrigin(ctx, b.storedOrigin, b.digest)
		}
		u, err := url.Parse(b.storedOrigin)
		if err == nil {
			repo, err := ParseRepository(u.Host, strings.TrimPrefix(u.Path, "/"))
			if err == nil && repo.Name() == b.repository {
				return b.repo.openOrigin(ctx, b.storedOrigin, b.digest)
			}
		}
	}
	if b.repository == "" {
		return nil, fs.ErrNotExist
	}
	raw, err := b.repo.get(ctx, "origin/"+b.repository+"/"+b.digest.String())
	if err != nil {
		return nil, err
	}
	switch scheme := string(raw); scheme {
	case "http", "https":
		return b.repo.openOrigin(ctx, scheme+"://"+b.repository, b.digest)
	default:
		return nil, fmt.Errorf("invalid origin scheme for %s", b.repository)
	}
}
