//go:build mooncake && cgo

package mooncake

/*
#cgo LDFLAGS: -lmooncake_store
#include <stdlib.h>
#include <store_c.h>
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"runtime"
	"sync"
	"unsafe"

	"github.com/MisaKokoro/image-mirror/internal/objectstore"
)

type readResult struct {
	data []byte
	err  error
}

type readOp struct {
	ctx   context.Context
	key   string
	reply chan readResult
}

type nativeStore struct {
	reads      chan readOp
	stop, done chan struct{}
	closeOnce  sync.Once
}

func Open(cfg Config) (Client, error) {
	s := &nativeStore{reads: make(chan readOp), stop: make(chan struct{}), done: make(chan struct{})}
	ready := make(chan error)
	go s.run(cfg, ready)
	if err := <-ready; err != nil {
		return nil, err
	}
	return s, nil
}

// The SDK worker owns the registered buffer. A timed-out caller can leave
// while an in-flight native call finishes, without releasing its memory early.
func (s *nativeStore) run(cfg Config, ready chan<- error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(s.done)
	h := C.mooncake_store_create()
	if h == nil {
		ready <- errors.New("Mooncake create failed")
		return
	}
	defer C.mooncake_store_destroy(h)
	var args []*C.char
	for _, v := range []string{cfg.Local, cfg.Metadata, "tcp", "", cfg.Master} {
		p := C.CString(v)
		defer C.free(unsafe.Pointer(p))
		args = append(args, p)
	}
	if rc := C.mooncake_store_setup(h, args[0], args[1], 0, 32<<20, args[2], args[3], args[4]); rc != 0 {
		ready <- fmt.Errorf("Mooncake setup: %d", rc)
		return
	}
	buf := C.malloc(objectstore.MaxObjectSize)
	if buf == nil {
		ready <- errors.New("Mooncake read buffer allocation failed")
		return
	}
	defer C.free(buf)
	if rc := C.mooncake_store_register_buffer(h, buf, objectstore.MaxObjectSize); rc != 0 {
		ready <- fmt.Errorf("Mooncake buffer registration: %d", rc)
		return
	}
	defer C.mooncake_store_unregister_buffer(h, buf)
	ready <- nil

	for {
		select {
		case <-s.stop:
			return
		case op := <-s.reads:
			if err := op.ctx.Err(); err != nil {
				op.reply <- readResult{err: err}
				continue
			}
			b, err := readObject(h, buf, op.key)
			op.reply <- readResult{b, err}
		}
	}
}

// OBJECT_NOT_FOUND in the Mooncake SDK.
const objectNotFound = -704

func readObject(h C.mooncake_store_t, buf unsafe.Pointer, key string) ([]byte, error) {
	k := C.CString(key)
	defer C.free(unsafe.Pointer(k))
	n := C.mooncake_store_get_size(h, k)
	if n == objectNotFound {
		return nil, fs.ErrNotExist
	}
	if n <= 0 || n > objectstore.MaxObjectSize {
		return nil, fmt.Errorf("Mooncake object size: %d", n)
	}
	got := C.mooncake_store_get_into(h, k, buf, C.size_t(n))
	if got == objectNotFound {
		return nil, fs.ErrNotExist
	}
	if got != n {
		return nil, fmt.Errorf("Mooncake read returned %d, expected %d", got, n)
	}
	return C.GoBytes(buf, C.int(n)), nil
}

func (s *nativeStore) Get(ctx context.Context, key string) ([]byte, error) {
	op := readOp{ctx, key, make(chan readResult, 1)}
	select {
	case <-s.done:
		return nil, fs.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	case s.reads <- op:
	}
	select {
	case r := <-op.reply:
		return r.data, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *nativeStore) Close() error {
	s.closeOnce.Do(func() { close(s.stop) })
	<-s.done
	return nil
}
