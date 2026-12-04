package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/MisaKokoro/image-mirror/internal/catalog"
	"github.com/MisaKokoro/image-mirror/internal/objectstore/mooncake"
	"github.com/MisaKokoro/image-mirror/internal/registryhttp"
	"github.com/MisaKokoro/image-mirror/internal/upstream"
	"k8s.io/klog/v2"
)

func main() {
	defer klog.Flush()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		klog.ErrorS(err, "mirror_failed")
		klog.Flush()
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	cfg, err := parseConfig(os.Args[1:], os.Stderr)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}
	s, err := mooncake.Open(cfg.Store)
	if err != nil {
		return err
	}
	defer s.Close()
	repo := catalog.New(s, cfg.ChunkSize, cfg.Timeout, upstream.Open, cfg.InfoCacheEntries)
	handler := registryhttp.New(repo, upstream.DownloadClient(cfg.Timeout))
	server := http.Server{Addr: cfg.Listen, Handler: handler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second}
	klog.InfoS("mirror_listen", "listen", cfg.Listen, "protocol", cfg.Store.Protocol, "chunksize", cfg.ChunkSize, "read_workers", cfg.Store.ReadWorkers, "info_cache_entries", cfg.InfoCacheEntries)
	result := make(chan error, 1)
	go func() { result <- server.ListenAndServe() }()
	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			_ = server.Close()
			return fmt.Errorf("drain HTTP requests: %w", err)
		}
		if err := <-result; !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}
