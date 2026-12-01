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
	"github.com/distribution/reference"
	"github.com/opencontainers/go-digest"
)

// OpenOrigin opens the original registry blob on the first cache miss of a read.
type OpenOrigin func(ctx context.Context, repositoryURL string, blob digest.Digest) (RangeReader, error)

type RangeReader interface {
	Size(context.Context) (int64, error)                                   // Used when the local blob layout is missing.
	ReadRange(ctx context.Context, start, end, size int64) ([]byte, error) // [start,end)
}

type Repository struct {
	store      objectstore.Reader
	chunkSize  int64
	timeout    time.Duration
	openOrigin OpenOrigin
}

// LayoutRoot is shared with the preheater and versions the on-store format.
const LayoutRoot = "image-mirror/v1/"

// New applies timeout per storage or origin operation. A nil openOrigin disables fallback.
func New(store objectstore.Reader, chunkSize int64, timeout time.Duration, openOrigin OpenOrigin) *Repository {
	return &Repository{store: store, chunkSize: chunkSize, timeout: timeout, openOrigin: openOrigin}
}

func (r *Repository) get(ctx context.Context, key string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	return r.store.Get(ctx, LayoutRoot+key)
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

// ParseRepository validates the two explicit parts of a wire reference.
// Docker Hub also uses registry-1.docker.io in OverlayBD's original blob URLs.
func ParseRepository(host, path string) (reference.Named, error) {
	switch host {
	case "registry-1.docker.io", "index.docker.io":
		host = "docker.io"
	}
	if host == "" || strings.Contains(host, "/") || (host == "docker.io" && !strings.Contains(path, "/")) {
		return nil, fmt.Errorf("incomplete repository")
	}
	ref, err := reference.Parse(host + "/" + path)
	named, ok := ref.(reference.Named)
	if err != nil || !ok || !reference.IsNameOnly(named) || reference.Domain(named) != host {
		return nil, fmt.Errorf("invalid repository")
	}
	return named, nil
}

// ResolveBlobURL accepts registered redirect URLs. Older mappings contain only a digest.
func (r *Repository) ResolveBlobURL(ctx context.Context, stableURL string) (digest.Digest, string, error) {
	raw, err := r.get(ctx, "url/"+digest.FromString(stableURL).String())
	if err != nil {
		return "", "", err
	}
	if d, err := digest.Parse(string(raw)); err == nil {
		return d, "", nil
	}
	var alias struct {
		Digest              digest.Digest
		SourceRepositoryURL string
	}
	if err := json.Unmarshal(raw, &alias); err != nil {
		return "", "", err
	}
	if err := alias.Digest.Validate(); err != nil {
		return "", "", err
	}
	// Legacy digest-only and digest+repository records support cache hits.
	// Origin.Open validates the explicit source URL before making any request.
	return alias.Digest, alias.SourceRepositoryURL, nil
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

func (r *Repository) MetadataSize(ctx context.Context, d digest.Digest) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	return r.store.Size(ctx, LayoutRoot+"meta/"+d.String())
}

func (r *Repository) Metadata(ctx context.Context, d digest.Digest) ([]byte, error) {
	raw, err := r.get(ctx, "meta/"+d.String())
	if err == nil && d.Algorithm().FromBytes(raw) != d {
		return nil, fmt.Errorf("metadata %s digest mismatch", d)
	}
	return raw, err
}
