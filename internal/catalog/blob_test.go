package catalog_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MisaKokoro/image-mirror/internal/catalog"
	"github.com/opencontainers/go-digest"
)

type readObject func(context.Context, string) ([]byte, error)

func (f readObject) Get(ctx context.Context, key string) ([]byte, error) { return f(ctx, key) }

type readRange func(context.Context, int64, int64, int64) ([]byte, error)

func (f readRange) Size(context.Context) (int64, error) {
	return 0, errors.New("unexpected origin HEAD")
}

func (f readRange) ReadRange(ctx context.Context, start, end, size int64) ([]byte, error) {
	return f(ctx, start, end, size)
}

func TestBlobReadBoundaries(t *testing.T) {
	const contents = "abcdefghij"
	d := digest.FromString(contents)
	root := "image-mirror/v2/blob/" + d.String() + "/"
	var keys []string
	store := readObject(func(ctx context.Context, key string) ([]byte, error) {
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("unbounded object read")
		}
		keys = append(keys, key)
		switch key {
		case root + "info":
			return []byte(`{"size":10}`), nil
		case root + "chunks/4/0":
			return []byte("abcd"), nil
		case root + "chunks/4/1", root + "chunks/4/2":
			return nil, fs.ErrNotExist
		default:
			t.Fatalf("unexpected key %q", key)
			return nil, nil
		}
	})
	var opens int
	var ranges []string
	open := func(ctx context.Context, repo string, blob digest.Digest) (catalog.RangeReader, error) {
		opens++
		if blob != d || repo != "https://registry.example/v2/team/repo/blobs/"+d.String() {
			t.Fatal(blob, repo)
		}
		return readRange(func(ctx context.Context, start, end, size int64) ([]byte, error) {
			if _, ok := ctx.Deadline(); !ok || size != int64(len(contents)) {
				t.Fatal("invalid origin request")
			}
			ranges = append(ranges, fmt.Sprintf("%d-%d", start, end))
			return []byte(contents[start:end]), nil
		}), nil
	}
	repo := catalog.New(store, 4, time.Second, open, 32)
	blob, err := repo.OpenBlob(t.Context(), d, "https://registry.example/v2/team/repo/blobs/"+d.String())
	if err != nil {
		t.Fatal(err)
	}
	for data, err := range blob.ReadRange(t.Context(), 2, 9) {
		if err != nil || string(data) != "cd" {
			t.Fatal(string(data), err)
		}
		break
	}
	if opens != 0 || !slices.Equal(keys, []string{root + "info", root + "chunks/4/0"}) {
		t.Fatal("read past consumer stop", opens, keys)
	}
	var result strings.Builder
	for data, err := range blob.ReadRange(t.Context(), 2, 9) {
		if err != nil {
			t.Fatal(err)
		}
		result.Write(data)
	}
	if result.String() != "cdefghi" || opens != 1 || !slices.Equal(ranges, []string{"4-8", "8-9"}) {
		t.Fatal(result.String(), opens, ranges)
	}
	n := len(keys)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, err := range blob.ReadRange(ctx, 0, 10) {
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if len(keys) != n {
			t.Fatal("cancelled read accessed store")
		}
		return
	}
	t.Fatal("missing cancellation error")
}

func (f readObject) Size(context.Context, string) (int64, error) { return 0, fs.ErrNotExist }

func (f readObject) GetRange(context.Context, string, int64, int64) ([]byte, error) {
	panic("legacy blob used range API")
}
