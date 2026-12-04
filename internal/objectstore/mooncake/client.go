// Package mooncake adapts the native Mooncake SDK to a read-only object store.
package mooncake

import (
	"io"

	"github.com/MisaKokoro/image-mirror/internal/objectstore"
)

type Client interface {
	objectstore.Reader
	io.Closer
}

const MaxReadWorkers = 64

type Config struct {
	Local, Metadata, Master string
	Protocol                string
	ReadWorkers             int
}
