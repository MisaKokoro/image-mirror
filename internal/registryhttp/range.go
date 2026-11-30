package registryhttp

import (
	"errors"
	"strconv"
	"strings"
)

type interval struct{ start, end int64 } // half-open

func parseRange(raw string, size int64) (interval, error) {
	if raw == "" {
		return interval{0, size}, nil
	}
	invalid := errors.New("invalid byte range")
	spec, ok := strings.CutPrefix(raw, "bytes=")
	if !ok || size == 0 {
		return interval{}, invalid
	}
	first, last, ok := strings.Cut(spec, "-")
	if !ok {
		return interval{}, invalid
	}
	number := func(s string) (int64, error) {
		if s == "" || strings.Trim(s, "0123456789") != "" {
			return 0, invalid
		}
		return strconv.ParseInt(s, 10, 64)
	}
	if first == "" {
		n, err := number(last)
		if err != nil || n == 0 {
			return interval{}, invalid
		}
		return interval{size - min(n, size), size}, nil
	}
	start, err := number(first)
	if err != nil || start >= size {
		return interval{}, invalid
	}
	if last == "" {
		return interval{start, size}, nil
	}
	end, err := number(last)
	if err != nil || end < start {
		return interval{}, invalid
	}
	return interval{start, min(end, size-1) + 1}, nil
}
