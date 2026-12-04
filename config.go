package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/MisaKokoro/image-mirror/internal/objectstore"
	"github.com/MisaKokoro/image-mirror/internal/objectstore/mooncake"
)

type config struct {
	Store            mooncake.Config
	Listen           string
	Timeout          time.Duration
	ChunkSize        int64
	InfoCacheEntries int
}

func parseConfig(args []string, output io.Writer) (config, error) {
	var cfg config
	flags := flag.NewFlagSet("image-mirror", flag.ContinueOnError)
	flags.SetOutput(output)
	path := flags.String("config", "", "path to a JSON configuration file")
	flags.StringVar(&cfg.Listen, "listen", "127.0.0.1:5000", "HTTP listen address")
	flags.StringVar(&cfg.Store.Master, "master", "", "Mooncake master host:port")
	flags.StringVar(&cfg.Store.Metadata, "metadata", "", "Mooncake metadata endpoint")
	flags.StringVar(&cfg.Store.Local, "local", "", "Mooncake client network address")
	flags.StringVar(&cfg.Store.Protocol, "protocol", mooncake.DefaultProtocol, "Mooncake transfer protocol (tcp)")
	flags.DurationVar(&cfg.Timeout, "timeout", 10*time.Second, "timeout per storage read or upstream range")
	chunk := flags.String("chunksize", "256KiB", "maximum layer bytes per SDK range read; legacy blob chunk size (bytes, KiB or MiB)")
	flags.IntVar(&cfg.Store.ReadWorkers, "read-workers", 4, "maximum concurrent Mooncake read operations (1-64)")
	flags.IntVar(&cfg.InfoCacheEntries, "info-cache-entries", 4096, "maximum number of cached blob sizes (0 disables caching)")
	if err := flags.Parse(args); err != nil {
		return cfg, err
	}
	if flags.NArg() != 0 {
		return cfg, fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	if *path != "" {
		if err := applyConfigFile(*path, flags); err != nil {
			return cfg, fmt.Errorf("config %q: %w", *path, err)
		}
	}
	n, err := parseChunkSize(*chunk)
	if err != nil {
		return cfg, err
	}
	cfg.ChunkSize = n
	switch {
	case cfg.Store.Master == "" || cfg.Store.Metadata == "" || cfg.Store.Local == "":
		return cfg, errors.New("master, metadata and local are required")
	case cfg.Store.Protocol == "":
		return cfg, errors.New("protocol must not be empty")
	case cfg.Timeout <= 0:
		return cfg, errors.New("timeout must be positive")
	case cfg.Store.ReadWorkers < 1 || cfg.Store.ReadWorkers > mooncake.MaxReadWorkers:
		return cfg, fmt.Errorf("read-workers must be between 1 and %d", mooncake.MaxReadWorkers)
	case cfg.InfoCacheEntries < 0:
		return cfg, errors.New("info-cache-entries must be nonnegative")
	}
	return cfg, nil
}

// Apply file values through the same parsers as flags, keeping explicit CLI overrides.
func applyConfigFile(path string, flags *flag.FlagSet) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if fields == nil {
		return errors.New("expected a JSON object")
	}
	explicit := make(map[string]bool)
	flags.Visit(func(f *flag.Flag) { explicit[f.Name] = true })
	for name, raw := range fields {
		f := flags.Lookup(name)
		if f == nil || name == "config" {
			return fmt.Errorf("unknown field %q", name)
		}
		var value string
		switch {
		case raw[0] == '"' && name != "read-workers" && name != "info-cache-entries":
			if err := json.Unmarshal(raw, &value); err != nil {
				return err
			}
		case name == "chunksize" || name == "read-workers" || name == "info-cache-entries":
			if _, err := strconv.ParseInt(string(raw), 10, 64); err != nil {
				return fmt.Errorf("%s: expected an integer", name)
			}
			value = string(raw)
		default:
			return fmt.Errorf("%s: expected a string", name)
		}
		if !explicit[name] {
			if err := flags.Set(name, value); err != nil {
				return err
			}
		}
	}
	return nil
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
