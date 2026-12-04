//go:build mooncake && cgo

package mooncake

/*
#include <stdlib.h>
#include <store_c.h>
*/
import "C"

import (
	"fmt"
	"unsafe"
)

func (t sdkTransport) setup(h C.mooncake_store_t, cfg Config) error {
	local := C.CString(cfg.Local)
	metadata := C.CString(cfg.Metadata)
	protocol := C.CString(t.protocol)
	device := C.CString(t.deviceName)
	master := C.CString(cfg.Master)
	defer C.free(unsafe.Pointer(local))
	defer C.free(unsafe.Pointer(metadata))
	defer C.free(unsafe.Pointer(protocol))
	defer C.free(unsafe.Pointer(device))
	defer C.free(unsafe.Pointer(master))

	if rc := C.mooncake_store_setup(h, local, metadata, 0, 32<<20, protocol, device, master); rc != 0 {
		return fmt.Errorf("Mooncake setup (%s): %d", t.protocol, rc)
	}
	return nil
}
