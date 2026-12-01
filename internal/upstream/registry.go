// Package upstream reads missing intervals from the original OCI registry.
package upstream

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/MisaKokoro/image-mirror/internal/catalog"
	"github.com/distribution/reference"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/opencontainers/go-digest"
)

type originClient struct {
	url    string
	client http.Client
}

// AllowedOrigins restricts registry access before resolving credentials or doing I/O.
func AllowedOrigins(list string) (catalog.OpenOrigin, error) {
	allowed := make(map[string]bool)
	if list != "" {
		for _, entry := range strings.Split(list, ",") {
			u, err := url.Parse(strings.TrimSpace(entry))
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
				return nil, fmt.Errorf("invalid origin registry %q", entry)
			}
			allowed[u.Scheme+"://"+strings.ToLower(u.Host)] = true
		}
	}
	return func(ctx context.Context, raw string, d digest.Digest) (catalog.RangeReader, error) {
		u, err := url.Parse(raw)
		if err != nil || !allowed[u.Scheme+"://"+strings.ToLower(u.Host)] {
			return nil, fmt.Errorf("origin registry is not configured")
		}
		return Open(ctx, raw, d)
	}, nil
}

func Open(ctx context.Context, raw string, d digest.Digest) (catalog.RangeReader, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("invalid origin repository URL")
	}
	opts := []name.Option{}
	if u.Scheme == "http" {
		opts = append(opts, name.Insecure)
	}
	repoName, err := catalog.ParseRepository(u.Host, strings.TrimPrefix(u.Path, "/"))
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
	endpoint := u.Scheme + "://" + repo.RegistryStr() + "/v2/" + repo.RepositoryStr() + "/blobs/" + d.String()
	return &originClient{endpoint, http.Client{Transport: rt}}, nil
}

func (o *originClient) Size(ctx context.Context) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, o.url, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := o.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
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
	resp, err := o.client.Do(req)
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
