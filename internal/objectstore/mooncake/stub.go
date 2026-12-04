//go:build !mooncake || !cgo

package mooncake

import (
	"errors"
)

func openSDK(cfg Config, transport sdkTransport) (Client, error) {
	return nil, errors.New("enable cgo, build with -tags mooncake and link libimage_mirror_sdk")
}
