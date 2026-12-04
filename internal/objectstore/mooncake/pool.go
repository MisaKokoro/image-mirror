package mooncake

import (
	"context"
	"fmt"
	"io/fs"
	"sync"

	"github.com/MisaKokoro/image-mirror/internal/objectstore"
)

type readResult struct {
	size int64
	data []byte
	err  error
}

type readOp struct {
	ctx            context.Context
	key            string
	offset, length int64
	sizeOnly       bool
	reply          chan readResult
}

type readPool struct {
	reads      chan readOp
	stop, done chan struct{}
	closeOnce  sync.Once
}

func newReadPool() *readPool {
	return &readPool{reads: make(chan readOp), stop: make(chan struct{}), done: make(chan struct{})}
}

func (s *readPool) serve(read func(readOp) readResult) {
	for {
		select {
		case <-s.stop:
			return
		case op := <-s.reads:
			if err := op.ctx.Err(); err != nil {
				op.reply <- readResult{err: err}
				continue
			}
			op.reply <- read(op)
		}
	}
}

func (s *readPool) Size(ctx context.Context, key string) (int64, error) {
	result := s.read(readOp{ctx: ctx, key: key, sizeOnly: true})
	return result.size, result.err
}

func (s *readPool) Get(ctx context.Context, key string) ([]byte, error) {
	result := s.read(readOp{ctx: ctx, key: key})
	return result.data, result.err
}

func (s *readPool) GetRange(ctx context.Context, key string, offset, length int64) ([]byte, error) {
	if offset < 0 || length <= 0 || length > objectstore.MaxChunkSize {
		return nil, fmt.Errorf("invalid Mooncake read offset %d length %d", offset, length)
	}
	result := s.read(readOp{ctx: ctx, key: key, offset: offset, length: length})
	return result.data, result.err
}

func (s *readPool) read(op readOp) readResult {
	ctx := op.ctx
	op.reply = make(chan readResult, 1)
	select {
	case <-s.stop:
		return readResult{err: fs.ErrClosed}
	case <-ctx.Done():
		return readResult{err: ctx.Err()}
	case s.reads <- op:
	}
	select {
	case r := <-op.reply:
		return r
	case <-ctx.Done():
		return readResult{err: ctx.Err()}
	}
}

func (s *readPool) Close() error {
	s.closeOnce.Do(func() { close(s.stop) })
	<-s.done
	return nil
}
