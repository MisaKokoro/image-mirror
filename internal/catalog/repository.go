// Package catalog reads the preheater's image layout and reconstructs blob
// ranges. It has no dependency on a particular store or client protocol.
package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/MisaKokoro/image-mirror/internal/objectstore"
	"github.com/opencontainers/go-digest"
)

// OpenOrigin opens the original registry blob on the first cache miss of a read.
type OpenOrigin func(ctx context.Context, repositoryURL string, blob digest.Digest) (RangeReader, error)

type RangeReader interface {
	ReadRange(ctx context.Context, start, end, size int64) ([]byte, error) // [start,end)
}

type Repository struct {
	store      objectstore.Reader
	prefix     string
	timeout    time.Duration
	openOrigin OpenOrigin
}

// New scopes reads to prefix and applies timeout per storage or origin operation.
// A nil openOrigin disables origin fallback.
func New(store objectstore.Reader, prefix string, timeout time.Duration, openOrigin OpenOrigin) *Repository {
	prefix = strings.Trim(prefix, "/")
	if prefix != "" {
		prefix += "/"
	}
	return &Repository{store: store, prefix: prefix, timeout: timeout, openOrigin: openOrigin}
}

func (r *Repository) get(ctx context.Context, key string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	return r.store.Get(ctx, r.prefix+key)
}

func (r *Repository) mappedDigest(ctx context.Context, key string) (digest.Digest, error) {
	raw, err := r.get(ctx, key)
	if err != nil {
		return "", err
	}
	d, err := digest.Parse(string(raw))
	if err != nil {
		return "", fmt.Errorf("invalid digest in %s: %w", key, err)
	}
	return d, nil
}

func (r *Repository) ResolveTag(ctx context.Context, canonicalTag string) (digest.Digest, error) {
	return r.mappedDigest(ctx, "ref/"+canonicalTag)
}

// ResolveBlobURL accepts the stable escaped URL without temporary query parameters.
func (r *Repository) ResolveBlobURL(ctx context.Context, stableURL string) (digest.Digest, error) {
	return r.mappedDigest(ctx, "url/"+digest.FromString(stableURL).String())
}

type Manifest struct {
	Data      []byte
	MediaType string
}

func (r *Repository) Manifest(ctx context.Context, d digest.Digest) (Manifest, error) {
	raw, err := r.get(ctx, "manifest/"+d.String())
	if err != nil {
		return Manifest{}, err
	}
	if d.Algorithm().FromBytes(raw) != d {
		return Manifest{}, fmt.Errorf("manifest %s digest mismatch", d)
	}
	var header struct {
		MediaType string
		Manifests json.RawMessage
	}
	if err := json.Unmarshal(raw, &header); err != nil {
		return Manifest{}, fmt.Errorf("decode manifest %s: %w", d, err)
	}
	if header.MediaType == "" {
		header.MediaType = "application/vnd.oci.image.manifest.v1+json"
		if header.Manifests != nil {
			header.MediaType = "application/vnd.oci.image.index.v1+json"
		}
	}
	return Manifest{Data: raw, MediaType: header.MediaType}, nil
}
