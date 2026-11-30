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
	"strings"
	"syscall"
	"time"

	"github.com/MisaKokoro/image-mirror/internal/catalog"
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

func run(ctx context.Context) error {
	listen := flag.String("listen", "127.0.0.1:5000", "HTTP listen address")
	master := flag.String("master", "", "Mooncake master host:port")
	metadata := flag.String("metadata", "", "Mooncake metadata endpoint")
	local := flag.String("local", "", "Mooncake client network address")
	prefix := flag.String("prefix", "image-mirror/v1", "Mooncake key prefix")
	ns := flag.String("default-registry", "docker.io", "registry for requests without ns")
	timeout := flag.Duration("timeout", 10*time.Second, "timeout per storage read or upstream range")
	flag.Parse()
	if *master == "" || *local == "" || *metadata == "" || *timeout <= 0 || strings.Trim(*prefix, "/") == "" {
		flag.Usage()
		return errors.New("invalid Mooncake configuration")
	}
	s, err := mooncake.Open(mooncake.Config{Local: *local, Metadata: *metadata, Master: *master})
	if err != nil {
		return err
	}
	defer s.Close()
	repo := catalog.New(s, *prefix, *timeout, upstream.Open)
	handler := registryhttp.New(repo, *ns)
	server := http.Server{Addr: *listen, Handler: handler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second}
	log.Printf("serving image mirror on %s", *listen)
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
