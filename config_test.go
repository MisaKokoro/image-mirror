package main

import (
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/MisaKokoro/image-mirror/internal/objectstore/mooncake"
)

func configFile(t *testing.T, data string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "image-mirror.json")
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestConfigSources(t *testing.T) {
	path := configFile(t, `{"master":"mc:50051","metadata":"http://mc/metadata","local":"10.0.0.1","listen":":8000","timeout":"3s","chunksize":1048576,"read-workers":7,"info-cache-entries":100}`)
	cfg, err := parseConfig([]string{"--read-workers=4", "--config", path, "--info-cache-entries", "0"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Store.Master != "mc:50051" || cfg.Store.Metadata != "http://mc/metadata" || cfg.Store.Local != "10.0.0.1" || cfg.Listen != ":8000" || cfg.Timeout != 3*time.Second || cfg.ChunkSize != 1<<20 || cfg.Store.ReadWorkers != 4 || cfg.InfoCacheEntries != 0 {
		t.Fatal(cfg)
	}
	flags := []string{"-master", "mc", "-metadata", "metadata", "-local", "local"}
	cfg, err = parseConfig(flags, io.Discard)
	if err != nil || cfg.Store.Protocol != "tcp" || cfg.ChunkSize != 256<<10 || cfg.Timeout != 10*time.Second || cfg.Listen != "127.0.0.1:5000" || cfg.Store.ReadWorkers != 4 || cfg.InfoCacheEntries != 4096 {
		t.Fatal(cfg, err)
	}
	cfg, err = parseConfig(append(flags, "-config="+configFile(t, `{"chunksize":"2MiB"}`)), io.Discard)
	if err != nil || cfg.ChunkSize != 2<<20 {
		t.Fatal(cfg, err)
	}
}

func TestConfigErrors(t *testing.T) {
	for _, tc := range []struct{ data, want string }{
		{`{"workers":5}`, "unknown field"}, {`{}`, "required"}, {`{"master":"a","local":"b","metadata":"c","read-workers":0}`, "read-workers"},
		{`{"chunksize":3.5}`, "chunksize"}, {`{"timeout":10}`, "timeout"}, {`{"local":null}`, "local"}, {`{}{}`, "invalid character"}, {`null`, "JSON object"},
	} {
		_, err := parseConfig([]string{"--config", configFile(t, tc.data)}, io.Discard)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want %q", tc.data, err, tc.want)
		}
	}
}

func TestMooncakeProtocol(t *testing.T) {
	for _, protocol := range []string{"ub", "rdma", "unknown"} {
		path := configFile(t, `{"master":"mc","metadata":"metadata","local":"local","protocol":"`+protocol+`"}`)
		args := []string{"--config", path}
		cfg, err := parseConfig(args, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := mooncake.Open(cfg.Store); err == nil || !strings.Contains(err.Error(), "unsupported Mooncake protocol "+strconv.Quote(protocol)) {
			t.Fatalf("protocol %q: got %v", protocol, err)
		}
		cfg, err = parseConfig(append(args, "--protocol", "tcp"), io.Discard)
		if err != nil || cfg.Store.Protocol != "tcp" {
			t.Fatalf("CLI override: protocol %q, error %v", cfg.Store.Protocol, err)
		}
	}
}
