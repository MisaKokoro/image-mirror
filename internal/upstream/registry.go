// Package upstream reads missing intervals from registry and download URLs.
package upstream

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/MisaKokoro/image-mirror/internal/catalog"
	"github.com/distribution/reference"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/opencontainers/go-digest"
)

type originClient struct {
	url      string
	client   *http.Client
	download bool
}

type Origins map[string]bool

func originKey(u *url.URL) string {
	host := strings.ToLower(u.Host)
	if u.Scheme == "https" {
		host = strings.TrimSuffix(host, ":443")
	}
	if u.Scheme == "http" {
		host = strings.TrimSuffix(host, ":80")
	}
	return u.Scheme + "://" + host
}

func AllowedOrigins(list string) (Origins, error) {
	allowed := Origins{}
	if list == "" {
		return allowed, nil
	}
	for _, entry := range strings.Split(list, ",") {
		u, err := url.Parse(strings.TrimSpace(entry))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
			return nil, fmt.Errorf("invalid origin %q", entry)
		}
		allowed[originKey(u)] = true
	}
	return allowed, nil
}

var ErrOriginDenied = errors.New("download origin is not configured")

// RoundTrip checks every anonymous download hop, including HTTP redirects.
func (o Origins) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.User != nil || !o[originKey(req.URL)] {
		return nil, ErrOriginDenied
	}
	return http.DefaultTransport.RoundTrip(req)
}

// A registry may redirect a blob GET to a signed download URL. Authenticate
// only requests to the original registry and check each other destination.
type registryTransport struct {
	origin   string
	registry http.RoundTripper
	allowed  Origins
}

func (t registryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.User != nil {
		return nil, ErrOriginDenied
	}
	if originKey(req.URL) == t.origin {
		return t.registry.RoundTrip(req)
	}
	download := req.Clone(req.Context())
	download.Header.Del("Authorization")
	download.Header.Del("Cookie")
	download.Header.Del("Referer")
	return t.allowed.RoundTrip(download)
}

func (o Origins) DownloadClient(timeout time.Duration) *http.Client {
	return &http.Client{Transport: o, Timeout: timeout}
}

// Open preserves the exact request URL. Registry credentials are resolved only for a registry blob path.
func (o Origins) Open(ctx context.Context, raw string, d digest.Digest) (catalog.RangeReader, error) {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || !o[originKey(u)] {
		return nil, ErrOriginDenied
	}
	path, registry := strings.CutPrefix(u.Path, "/v2/")
	repository, blob := strings.CutSuffix(path, "/blobs/"+d.String())
	if !registry || !blob {
		return &originClient{url: raw, client: o.DownloadClient(0), download: true}, nil
	}
	opts := []name.Option{}
	if u.Scheme == "http" {
		opts = append(opts, name.Insecure)
	}
	repoName, err := catalog.ParseRepository(u.Host, repository)
	if err != nil {
		return nil, err
	}
	reg, err := name.NewRegistry(u.Host, opts...)
	if err != nil {
		return nil, err
	}
	repo := reg.Repo(reference.Path(repoName))
	auth, err := authn.Resolve(ctx, authn.DefaultKeychain, repo)
	if err != nil {
		return nil, err
	}
	rt, err := transport.NewWithContext(ctx, repo.Registry, auth, http.DefaultTransport, []string{repo.Scope("pull")})
	if err != nil {
		return nil, err
	}
	return &originClient{url: raw, client: &http.Client{Transport: registryTransport{origin: originKey(u), registry: rt, allowed: o}}}, nil
}

func (o *originClient) Size(ctx context.Context) (int64, error) {
	method := http.MethodHead
	// Signed URLs may authorize GET only.
	if o.download {
		method = http.MethodGet
	}
	req, err := http.NewRequestWithContext(ctx, method, o.url, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept-Encoding", "identity")
	if o.download {
		req.Header.Set("Range", "bytes=0-0")
	}
	resp, err := o.do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if o.download && resp.StatusCode == http.StatusPartialContent {
		size, ok := strings.CutPrefix(resp.Header.Get("Content-Range"), "bytes 0-0/")
		n, err := strconv.ParseInt(size, 10, 64)
		if !ok || err != nil || n < 1 {
			return 0, fmt.Errorf("invalid download size")
		}
		return n, nil
	}
	if o.download && resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && resp.Header.Get("Content-Range") == "bytes */0" {
		return 0, nil
	}
	if resp.StatusCode != http.StatusOK || resp.ContentLength < 0 ||
		(resp.Header.Get("Content-Encoding") != "" && resp.Header.Get("Content-Encoding") != "identity") {
		return 0, fmt.Errorf("cannot determine origin blob size (HTTP %d, length %d)", resp.StatusCode, resp.ContentLength)
	}
	return resp.ContentLength, nil
}

func (o *originClient) ReadRange(ctx context.Context, start, end, size int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", o.url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end-1))
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := o.do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	want := fmt.Sprintf("bytes %d-%d/%d", start, end-1, size)
	encoding := resp.Header.Get("Content-Encoding")
	if resp.StatusCode != 206 || resp.Header.Get("Content-Range") != want || (encoding != "" && encoding != "identity") {
		return nil, fmt.Errorf("unexpected origin response to range (%d)", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, end-start+1))
	if err == nil && int64(len(data)) != end-start {
		err = fmt.Errorf("invalid origin range length")
	}
	return data, err
}

// Avoid recording temporary download signatures in logs when a transport fails.
func (o *originClient) do(req *http.Request) (*http.Response, error) {
	resp, err := o.client.Do(req)
	var e *url.Error
	if errors.As(err, &e) {
		return nil, e.Err
	}
	return resp, err
}
