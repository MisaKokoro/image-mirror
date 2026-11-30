//go:build !mooncake

package main

import (
	"errors"
	"io"
)

func openStore(local, metadata, master string) (interface {
	store
	io.Closer
}, error) {
	return nil, errors.New("build with -tags mooncake and link libmooncake_store")
}
