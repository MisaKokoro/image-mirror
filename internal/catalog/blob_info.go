package catalog

import (
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"sync"

	"github.com/opencontainers/go-digest"
	"golang.org/x/sync/singleflight"
	"k8s.io/klog/v2"
)

type blobLayout struct {
	size   int64
	legacy bool
}
type blobSizeEntry struct {
	digest digest.Digest
	layout blobLayout
}

// Only validated Mooncake sizes enter this cache. A digest identifies immutable content.
type blobInfoCache struct {
	capacity int
	mu       sync.Mutex
	entries  map[digest.Digest]*list.Element
	recent   list.List
	loads    singleflight.Group
}

func newBlobInfoCache(capacity int) *blobInfoCache {
	return &blobInfoCache{capacity: capacity, entries: make(map[digest.Digest]*list.Element)}
}

func (c *blobInfoCache) lookup(d digest.Digest) (blobLayout, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entries[d]
	if e == nil {
		return blobLayout{}, false
	}
	c.recent.MoveToFront(e)
	return e.Value.(blobSizeEntry).layout, true
}

func (c *blobInfoCache) remember(d digest.Digest, layout blobLayout) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[d] = c.recent.PushFront(blobSizeEntry{d, layout})
	if c.recent.Len() > c.capacity {
		oldest := c.recent.Back()
		delete(c.entries, c.recent.Remove(oldest).(blobSizeEntry).digest)
	}
}

func (c *blobInfoCache) layout(ctx context.Context, d digest.Digest, load func(context.Context, digest.Digest) (blobLayout, error)) (blobLayout, error) {
	if err := ctx.Err(); err != nil {
		return blobLayout{}, err
	}
	if c.capacity <= 0 {
		return load(ctx, d)
	}
	if n, ok := c.lookup(d); ok {
		klog.FromContext(ctx).Info("blob_info_cache", "result", "hit", "digest", d, "size", n.size)
		return n, nil
	}
	ch := c.loads.DoChan(d.String(), func() (any, error) {
		if n, ok := c.lookup(d); ok {
			return n, nil
		}
		// load installs the storage timeout. A disconnected first caller cannot cancel its peers.
		n, err := load(context.WithoutCancel(ctx), d)
		if err == nil {
			c.remember(d, n)
		}
		return n, err
	})
	select {
	case <-ctx.Done():
		return blobLayout{}, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return blobLayout{}, res.Err
		}
		if res.Shared {
			klog.FromContext(ctx).Info("blob_info_cache", "result", "shared", "digest", d, "size", res.Val.(blobLayout).size)
		}
		return res.Val.(blobLayout), nil
	}
}

func (r *Repository) loadLayout(ctx context.Context, d digest.Digest) (blobLayout, error) {
	size, err := r.size(ctx, layerKey(d))
	if !errors.Is(err, fs.ErrNotExist) {
		return blobLayout{size: size}, err
	}
	// Objects preheated with the chunk layout still have a pinned info object.
	raw, err := r.get(ctx, "blob/"+d.String()+"/info")
	if err != nil {
		return blobLayout{}, err
	}
	var info struct {
		Size *int64 `json:"size"`
	}
	if err := json.Unmarshal(raw, &info); err != nil {
		return blobLayout{}, fmt.Errorf("decode blob %s: %w", d, err)
	}
	if info.Size == nil || *info.Size < 0 {
		return blobLayout{}, fmt.Errorf("invalid blob dimensions for %s", d)
	}
	return blobLayout{size: *info.Size, legacy: true}, nil
}
