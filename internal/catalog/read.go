package catalog

import (
	"context"
	"errors"
	"io"
	"io/fs"

	"k8s.io/klog/v2"
)

func readResult(logger klog.Logger, key string, n int64, err error) {
	// Attribute the result to the same lookup as the corresponding read.
	logger = logger.WithCallDepth(1)
	switch {
	case err == nil:
		logger.Info("mooncake_result", "result", "hit", "size", n, "key", key)
	case errors.Is(err, fs.ErrNotExist):
		logger.Info("mooncake_result", "result", "miss", "key", key)
	default:
		logger.Error(err, "mooncake_result", "result", "error", "key", key)
	}
}

func (r *Repository) get(ctx context.Context, relativeKey string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	key := LayoutRoot + relativeKey
	logger := klog.FromContext(ctx).WithCallDepth(1).WithValues("op", "get")
	logger.Info("mooncake_read", "key", key)

	data, err := r.store.Get(ctx, key)
	readResult(logger, key, int64(len(data)), err)
	return data, err
}

func (r *Repository) size(ctx context.Context, relativeKey string) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	key := LayoutRoot + relativeKey
	logger := klog.FromContext(ctx).WithCallDepth(1).WithValues("op", "size")
	logger.Info("mooncake_read", "key", key)

	n, err := r.store.Size(ctx, key)
	readResult(logger, key, n, err)
	return n, err
}

func (r *Repository) getRange(ctx context.Context, relativeKey string, offset, length int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	key := LayoutRoot + relativeKey
	logger := klog.FromContext(ctx).WithCallDepth(1).WithValues("op", "get_range", "offset", offset, "length", length)
	logger.Info("mooncake_read", "key", key)
	data, err := r.store.GetRange(ctx, key, offset, length)
	if err == nil && int64(len(data)) != length {
		err = io.ErrUnexpectedEOF
	}
	readResult(logger, key, int64(len(data)), err)
	return data, err
}
