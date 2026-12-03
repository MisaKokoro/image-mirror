package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/MisaKokoro/image-mirror/internal/catalog"
	"github.com/MisaKokoro/image-mirror/internal/objectstore"
	"github.com/MisaKokoro/image-mirror/internal/objectstore/mooncake"
	"github.com/MisaKokoro/image-mirror/internal/registryhttp"
	"github.com/MisaKokoro/image-mirror/internal/upstream"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		log.Fatal(err)
	}
}

func parseChunkSize(value string) (int64, error) {
	units := int64(1)
	number := strings.ToLower(value)
	switch {
	case strings.HasSuffix(number, "kib"):
		units, number = 1<<10, strings.TrimSuffix(number, "kib")
	case strings.HasSuffix(number, "mib"):
		units, number = 1<<20, strings.TrimSuffix(number, "mib")
	}
	n, err := strconv.ParseUint(number, 10, 64)
	if err != nil || n == 0 || n > uint64(objectstore.MaxChunkSize/units) {
		return 0, fmt.Errorf("invalid --chunksize %q: expected 1 byte to 16 MiB", value)
	}
	return int64(n) * units, nil
}

func run(ctx context.Context) error {
	listen := flag.String("listen", "127.0.0.1:5000", "HTTP listen address")
	master := flag.String("master", "", "Mooncake master host:port")
	metadata := flag.String("metadata", "", "Mooncake metadata endpoint")
	local := flag.String("local", "", "Mooncake client network address")
	timeout := flag.Duration("timeout", 10*time.Second, "timeout per storage read or upstream range")
	chunk := flag.String("chunksize", "256KiB", "blob chunk size shared with the preheater (bytes, KiB or MiB)")
	workers := flag.Int("read-workers", 4, "maximum concurrent Mooncake read operations (1-64)")
	infoEntries := flag.Int("info-cache-entries", 4096, "maximum number of cached blob sizes (0 disables caching)")
	flag.Parse()
	if *infoEntries < 0 {
		return errors.New("info-cache-entries must be nonnegative")
	}
	chunkSize, err := parseChunkSize(*chunk)
	if err != nil {
		return err
	}
	if *master == "" || *local == "" || *metadata == "" || *timeout <= 0 {
		flag.Usage()
		return errors.New("invalid Mooncake configuration")
	}
	s, err := mooncake.Open(mooncake.Config{Local: *local, Metadata: *metadata, Master: *master, ReadWorkers: *workers})
	if err != nil {
		return err
	}
	defer s.Close()
	repo := catalog.New(s, chunkSize, *timeout, upstream.Open, *infoEntries)
	handler := registryhttp.New(repo, upstream.DownloadClient(*timeout))
	server := http.Server{Addr: *listen, Handler: handler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second}
	log.Printf("serving image mirror on %s (chunksize=%d bytes, read-workers=%d, info-cache-entries=%d)", *listen, chunkSize, *workers, *infoEntries)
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
