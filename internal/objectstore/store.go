// Package objectstore defines the read-only object contract shared by the
// preheated image catalog and its storage adapters.
package objectstore

import "context"

const MaxChunkSize = 16 << 20

// Reader returns the complete object. Missing keys must match fs.ErrNotExist.
// Concurrent calls must be safe and callers may retain the returned bytes.
type Reader interface {
	Size(ctx context.Context, key string) (int64, error)
	Get(ctx context.Context, key string) ([]byte, error)
}
