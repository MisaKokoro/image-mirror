//go:build mooncake && cgo

package mooncake

/*
#cgo CFLAGS: -I${SRCDIR}/../../../native/mooncake
#cgo !mooncake_static,!mooncake_cpp_shared LDFLAGS: -limage_mirror_sdk
#cgo mooncake_cpp_shared,!mooncake_static CXXFLAGS: -std=c++20 -I${SRCDIR}/../../../native/mooncake
#cgo mooncake_cpp_shared,!mooncake_static LDFLAGS: -lmooncake_store -lstdc++
#include <stdlib.h>
#include "bridge.h"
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

func openSDK(cfg Config, transport sdkTransport) (Client, error) {
	if cfg.ReadWorkers < 1 || cfg.ReadWorkers > MaxReadWorkers {
		return nil, fmt.Errorf("read-workers must be between 1 and %d", MaxReadWorkers)
	}
	s := newReadPool()
	ready := make(chan error)
	go s.run(cfg, transport, ready)
	if err := <-ready; err != nil {
		<-s.done
		return nil, err
	}
	return s, nil
}

// The owner releases SDK resources only after all synchronous native reads finish.
func (s *readPool) run(cfg Config, transport sdkTransport, ready chan<- error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(s.done)
	h := C.mirror_create()
	if h == nil {
		ready <- errors.New("Mooncake create failed")
		return
	}
	defer C.mirror_destroy(h)
	if err := transport.setup(h, cfg); err != nil {
		ready <- err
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
		if rc := C.mirror_register(h, buf, objectstore.MaxChunkSize); rc != 0 {
			ready <- fmt.Errorf("Mooncake buffer registration: %d", rc)
			return
		}
		defer C.mirror_unregister(h, buf)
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

func readObject(h *C.mirror_store, buf unsafe.Pointer, op readOp) readResult {
	k := C.CString(op.key)
	defer C.free(unsafe.Pointer(k))
	if op.length > 0 {
		got := C.mirror_range(h, k, buf, C.size_t(op.offset), C.size_t(op.length))
		return copyRead(buf, int64(got), op.length)
	}
	n := C.mirror_size(h, k)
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
		if rc := C.mirror_register(h, buf, C.size_t(n)); rc != 0 {
			return readResult{err: fmt.Errorf("register %d byte read buffer: %d", n, rc)}
		}
		defer C.mirror_unregister(h, buf)
	}
	got := C.mirror_get(h, k, buf, C.size_t(n))
	return copyRead(buf, int64(got), int64(n))
}

func copyRead(buf unsafe.Pointer, got, n int64) readResult {
	if got == objectNotFound {
		return readResult{err: fs.ErrNotExist}
	}
	if got != n {
		return readResult{err: fmt.Errorf("Mooncake read returned %d, expected %d", got, n)}
	}
	return readResult{size: n, data: append([]byte(nil), unsafe.Slice((*byte)(buf), int(n))...)}
}
