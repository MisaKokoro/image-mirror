package mooncake

import (
	"context"
	"errors"
	"io/fs"
	"sync"
	"testing"
	"testing/synctest"
)

func TestReadPoolBoundsConcurrencyAndDrainsOnClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newReadPool()
		entered := make(chan string, 3)
		release := make(chan struct{})
		var workers sync.WaitGroup
		for range 2 {
			workers.Go(func() {
				s.serve(func(op readOp) readResult {
					entered <- op.key
					<-release
					return readResult{data: []byte(op.key)}
				})
			})
		}
		go func() { workers.Wait(); close(s.done) }()
		ctx, cancel := context.WithCancel(t.Context())
		abandoned := make(chan error, 1)
		go func() { _, err := s.Get(ctx, "slow"); abandoned <- err }()
		if key := <-entered; key != "slow" {
			t.Fatal(key)
		}
		second := make(chan string, 1)
		go func() { b, _ := s.Get(t.Context(), "second"); second <- string(b) }()
		if key := <-entered; key != "second" {
			t.Fatal(key)
		}
		cancel()
		if err := <-abandoned; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		queued := make(chan error, 1)
		go func() { _, err := s.Size(t.Context(), "queued"); queued <- err }()
		synctest.Wait()
		go s.Close()
		if err := <-queued; !errors.Is(err, fs.ErrClosed) {
			t.Fatal(err)
		}
		select {
		case <-s.done:
			t.Fatal("released in-flight buffers")
		default:
		}
		close(release)
		if data := <-second; data != "second" {
			t.Fatal(data)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		if len(entered) != 0 {
			t.Fatal("started an extra native read")
		}
	})
}
