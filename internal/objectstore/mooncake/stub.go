//go:build !mooncake || !cgo

package mooncake

import (
	"errors"
)

func Open(cfg Config) (Client, error) {
	return nil, errors.New("enable cgo, build with -tags mooncake and link libmooncake_store")
}
