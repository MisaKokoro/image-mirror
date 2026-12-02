package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"strconv"

	"github.com/opencontainers/go-digest"
)

// BlobSource identifies a registry repository or a recognized redirect with a legacy URL mapping.
type BlobSource struct {
	RepositoryURL string
	RedirectURL   string
}

type Blob struct {
	repo      *Repository
	digest    digest.Digest
	keyPrefix string
	size      int64
	source    BlobSource
	remote    RangeReader // Reused if the size was obtained from the origin.
}

func (r *Repository) OpenBlob(ctx context.Context, d digest.Digest, source BlobSource) (*Blob, error) {
	root := "blob/" + d.String() + "/"
	b := &Blob{repo: r, digest: d, keyPrefix: root + "chunks/" + strconv.FormatInt(r.chunkSize, 10) + "/", source: source}
	raw, err := r.get(ctx, root+"info")
	if errors.Is(err, fs.ErrNotExist) && r.openOrigin != nil {
		// The request identifies the origin even if the cached size is missing.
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
		Size                *int64 `json:"size"`
		SourceRepositoryURL string `json:"sourceRepositoryURL"`
	}
	if err := json.Unmarshal(raw, &info); err != nil {
		return nil, fmt.Errorf("decode blob %s: %w", d, err)
	}
	if info.Size == nil || *info.Size < 0 {
		return nil, fmt.Errorf("invalid blob dimensions for %s", d)
	}
	b.size = *info.Size
	if b.source.RepositoryURL == "" {
		b.source.RepositoryURL = info.SourceRepositoryURL
	}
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
			data, err := b.repo.get(ctx, b.keyPrefix+strconv.FormatInt(index, 10))
			if err == nil {
				if int64(len(data)) != length {
					err = fmt.Errorf("expected %d bytes, got %d", length, len(data))
				} else {
					data = data[pos-base : next-base]
				}
			}
			if errors.Is(err, fs.ErrNotExist) && b.repo.openOrigin != nil && ctx.Err() == nil {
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

func (b *Blob) openSource(ctx context.Context) (RangeReader, error) {
	repository := b.source.RepositoryURL
	if repository == "" && b.source.RedirectURL != "" {
		d, legacy, err := b.repo.ResolveBlobURL(ctx, b.source.RedirectURL)
		if err != nil {
			return nil, err
		}
		if d != b.digest {
			return nil, fmt.Errorf("conflicting redirect digest: %s", d)
		}
		repository = legacy
	}
	if repository == "" {
		return nil, fs.ErrNotExist
	}
	return b.repo.openOrigin(ctx, repository, b.digest)
}
