//go:build mooncake && cgo

package mooncake

/*
#cgo LDFLAGS: -lmooncake_store
#include <stdlib.h>
#include <store_c.h>
*/
import "C"

import (
	"errors"
	"fmt"
	"io/fs"
	"runtime"
	"sync"
	"unsafe"

	"github.com/MisaKokoro/image-mirror/internal/objectstore"
)

func Open(cfg Config) (Client, error) {
	if cfg.ReadWorkers < 1 || cfg.ReadWorkers > MaxReadWorkers {
		return nil, fmt.Errorf("read-workers must be between 1 and %d", MaxReadWorkers)
	}
	s := newReadPool()
	ready := make(chan error)
	go s.run(cfg, ready)
	if err := <-ready; err != nil {
		<-s.done
		return nil, err
	}
	return s, nil
}

// The owner releases SDK resources only after all synchronous native reads finish.
func (s *readPool) run(cfg Config, ready chan<- error) {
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
	var buffers []unsafe.Pointer
	for range cfg.ReadWorkers {
		buf := C.malloc(objectstore.MaxChunkSize)
		if buf == nil {
			ready <- errors.New("Mooncake read buffer allocation failed")
			return
		}
		defer C.free(buf)
		if rc := C.mooncake_store_register_buffer(h, buf, objectstore.MaxChunkSize); rc != 0 {
			ready <- fmt.Errorf("Mooncake buffer registration: %d", rc)
			return
		}
		defer C.mooncake_store_unregister_buffer(h, buf)
		buffers = append(buffers, buf)
	}
	var workers sync.WaitGroup
	for _, buf := range buffers {
		workers.Go(func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			s.serve(func(op readOp) readResult { return readObject(h, buf, op) })
		})
	}
	ready <- nil
	workers.Wait()
}

// OBJECT_NOT_FOUND in the Mooncake SDK.
const objectNotFound = -704

func readObject(h C.mooncake_store_t, buf unsafe.Pointer, op readOp) readResult {
	k := C.CString(op.key)
	defer C.free(unsafe.Pointer(k))
	n := C.mooncake_store_get_size(h, k)
	if n == objectNotFound {
		return readResult{err: fs.ErrNotExist}
	}
	if n < 0 {
		return readResult{err: fmt.Errorf("Mooncake get_size: %d", n)}
	}
	result := readResult{size: int64(n)}
	if op.sizeOnly || n == 0 {
		return result
	}
	if uint64(n) > uint64(^uint(0)>>1) {
		return readResult{err: errors.New("object exceeds addressable memory")}
	}
	if n > objectstore.MaxChunkSize {
		buf = C.malloc(C.size_t(n))
		if buf == nil {
			return readResult{err: fmt.Errorf("allocate %d byte read buffer", n)}
		}
		defer C.free(buf)
		if rc := C.mooncake_store_register_buffer(h, buf, C.size_t(n)); rc != 0 {
			return readResult{err: fmt.Errorf("register %d byte read buffer: %d", n, rc)}
		}
		defer C.mooncake_store_unregister_buffer(h, buf)
	}
	got := C.mooncake_store_get_into(h, k, buf, C.size_t(n))
	if got == objectNotFound {
		return readResult{err: fs.ErrNotExist}
	}
	if got != n {
		return readResult{err: fmt.Errorf("Mooncake read returned %d, expected %d", got, n)}
	}
	result.data = append([]byte(nil), unsafe.Slice((*byte)(buf), int(n))...)
	return result
}
