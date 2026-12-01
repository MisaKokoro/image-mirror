package upstream_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/MisaKokoro/image-mirror/internal/upstream"
	"github.com/opencontainers/go-digest"
)

func TestRejectInvalidRangeResponse(t *testing.T) {
	for _, tc := range []struct {
		name               string
		status             int
		contentRange, body string
	}{
		{"range ignored", 200, "", "abcd"},
		{"wrong offset", 206, "bytes 0-1/4", "ab"},
		{"short response", 206, "bytes 1-2/4", "b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v2/" {
					return
				}
				if r.Header.Get("Range") != "bytes=1-2" {
					t.Errorf("unexpected range %q", r.Header.Get("Range"))
				}
				w.Header().Set("Content-Range", tc.contentRange)
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			src, err := upstream.Open(t.Context(), server.URL+"/team/test", digest.FromString("abcd"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := src.ReadRange(t.Context(), 1, 3, 4); err == nil {
				t.Fatal("accepted invalid origin response")
			}
		})
	}
}

func TestOriginAllowlist(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer server.Close()
	open, err := upstream.AllowedOrigins(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{"https" + server.URL[4:] + "/team/repo", server.URL + ".example/team/repo", "https://registry.example/team/repo"} {
		if _, err := open(t.Context(), raw, digest.FromString("layer")); err == nil {
			t.Fatal("allowed unconfigured origin", raw)
		}
	}
	if _, err := open(t.Context(), server.URL+"/team/repo", digest.FromString("layer")); err != nil {
		t.Fatal(err)
	}
}
