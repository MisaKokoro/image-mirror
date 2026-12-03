package mooncake

import (
	"context"
	"io/fs"
	"sync"
)

type readResult struct {
	size int64
	data []byte
	err  error
}

type readOp struct {
	ctx      context.Context
	key      string
	sizeOnly bool
	reply    chan readResult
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
	result := s.read(ctx, key, true)
	return result.size, result.err
}

func (s *readPool) Get(ctx context.Context, key string) ([]byte, error) {
	result := s.read(ctx, key, false)
	return result.data, result.err
}

func (s *readPool) read(ctx context.Context, key string, sizeOnly bool) readResult {
	op := readOp{ctx: ctx, key: key, sizeOnly: sizeOnly, reply: make(chan readResult, 1)}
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
