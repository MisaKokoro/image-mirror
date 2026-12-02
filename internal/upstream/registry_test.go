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
			d := digest.FromString("abcd")
			src, err := upstream.Open(t.Context(), server.URL+"/v2/team/test/blobs/"+d.String(), d)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := src.ReadRange(t.Context(), 1, 3, 4); err == nil {
				t.Fatal("accepted invalid origin response")
			}
		})
	}
}

func TestRegistryRedirectToDownloadURL(t *testing.T) {
	download := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.RequestURI != "/data?sig=a%2Fb" || r.Header.Get("Range") != "bytes=0-0" {
			t.Errorf("unexpected download request: %v %v", r.RequestURI, r.Header)
		}
		w.Header().Set("Content-Range", "bytes 0-0/1")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = io.WriteString(w, "a")
	}))
	defer download.Close()
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/" {
			http.Redirect(w, r, download.URL+"/data?sig=a%2Fb", http.StatusTemporaryRedirect)
		}
	}))
	defer registry.Close()
	d := digest.FromString("a")
	src, err := upstream.Open(t.Context(), registry.URL+"/v2/team/test/blobs/"+d.String(), d)
	if err != nil {
		t.Fatal(err)
	}
	data, err := src.ReadRange(t.Context(), 0, 1, 1)
	if string(data) != "a" || err != nil {
		t.Fatalf("download: %q %v", data, err)
	}
}
