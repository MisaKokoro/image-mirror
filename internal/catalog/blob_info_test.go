package catalog

import (
	"context"
	"errors"
	"io/fs"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/opencontainers/go-digest"
)

func TestInfoCacheConcurrentMissAndCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cache := newBlobInfoCache(1)
		d := digest.FromString("layer")
		var calls atomic.Int32
		release := make(chan struct{})
		load := func(ctx context.Context, _ digest.Digest) (int64, error) {
			calls.Add(1)
			<-release
			return 17, ctx.Err()
		}
		ctx, cancel := context.WithCancel(t.Context())
		first := make(chan error, 1)
		go func() { _, err := cache.size(ctx, d, load); first <- err }()
		synctest.Wait()
		const clients = 24
		for range clients {
			go func() {
				if size, err := cache.size(t.Context(), d, load); size != 17 || err != nil {
					t.Errorf("size %d, error %v", size, err)
				}
			}()
		}
		synctest.Wait()
		cancel()
		if err := <-first; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		close(release)
		synctest.Wait()
		if size, err := cache.size(t.Context(), d, load); size != 17 || err != nil || calls.Load() != 1 {
			t.Fatalf("size %d, error %v, reads %d", size, err, calls.Load())
		}
	})
}

func TestInfoCacheEvictionAndRetry(t *testing.T) {
	cache := newBlobInfoCache(2)
	reads := 0
	load := func(_ context.Context, _ digest.Digest) (int64, error) {
		reads++
		if reads == 1 {
			return 0, fs.ErrNotExist
		}
		return 0, nil // empty blobs also have a cacheable size
	}
	for i, name := range []string{"a", "a", "b", "a", "c", "b"} {
		n, err := cache.size(t.Context(), digest.FromString(name), load)
		if i == 0 && !errors.Is(err, fs.ErrNotExist) || i > 0 && err != nil || n != 0 {
			t.Fatal(i, n, err)
		}
	}
	if reads != 5 {
		t.Fatalf("store reads %d, want 5", reads)
	}
}
