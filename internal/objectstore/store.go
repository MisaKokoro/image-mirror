// Package objectstore defines the read-only object contract shared by the
// preheated image catalog and its storage adapters.
package objectstore

import "context"

const MaxChunkSize = 16 << 20

// Reader supports whole objects and bounded byte ranges. Missing keys must match fs.ErrNotExist.
// Concurrent calls must be safe and callers may retain the returned bytes.
type Reader interface {
	Size(ctx context.Context, key string) (int64, error)
	Get(ctx context.Context, key string) ([]byte, error)
	// GetRange reads exactly length bytes at offset; length is in [1, MaxChunkSize].
	GetRange(ctx context.Context, key string, offset, length int64) ([]byte, error)
}
