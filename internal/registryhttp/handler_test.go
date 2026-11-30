package registryhttp_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MisaKokoro/image-mirror/internal/catalog"
	"github.com/MisaKokoro/image-mirror/internal/registryhttp"
	"github.com/MisaKokoro/image-mirror/internal/upstream"
	"github.com/opencontainers/go-digest"
)

type objects map[string][]byte

func (s objects) Get(_ context.Context, k string) ([]byte, error) {
	b, ok := s[k]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return b, nil
}

func newMirror(s objects, ns string, timeout time.Duration) http.Handler {
	return registryhttp.New(catalog.New(s, "", timeout, upstream.Open), ns)
}

func request(m http.Handler, method, path, span string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, nil)
	if span != "" {
		r.Header.Set("Range", span)
	}
	w := httptest.NewRecorder()
	m.ServeHTTP(w, r)
	return w
}

func TestManifest(t *testing.T) {
	data := []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[]}`)
	d := digest.FromBytes(data).String()
	s := objects{"ref/docker.io/library/ubuntu:latest": []byte(d), "manifest/" + d: data}
	m := newMirror(s, "docker.io", time.Second)
	for _, path := range []string{"/v2/ubuntu/manifests/latest", "/v2/library/ubuntu/manifests/latest?ns=docker.io", "/v2/library/ubuntu/manifests/" + d} {
		for _, method := range []string{"GET", "HEAD"} {
			w := request(m, method, path, "")
			if w.Code != 200 || w.Header().Get("Docker-Content-Digest") != d || w.Header().Get("Content-Type") != "application/vnd.oci.image.index.v1+json" || (method == "GET" && !bytes.Equal(w.Body.Bytes(), data)) || (method == "HEAD" && w.Body.Len() != 0) {
				t.Fatal(path, method, w.Result())
			}
		}
	}
	if w := request(m, "GET", "/v2/library/ubuntu/manifests/latest?ns=example.com", ""); w.Code != 404 || !strings.Contains(w.Body.String(), "MANIFEST_UNKNOWN") {
		t.Fatal(w)
	}
	s["manifest/"+d] = []byte("{}")
	if request(m, "GET", "/v2/ubuntu/manifests/latest", "").Code != 503 {
		t.Fatal("accepted corrupt manifest")
	}
}

func TestBlobRanges(t *testing.T) {
	d := digest.FromString("0123456789").String()
	root := "blob/" + d + "/"
	s := objects{root + "info": []byte(`{"size":10,"chunkSize":4}`), root + "chunks/0": []byte("0123"), root + "chunks/1": []byte("4567"), root + "chunks/2": []byte("89")}
	m := newMirror(s, "docker.io", time.Second)
	alias := "https://storage.example/opaque%20file"
	s["url/"+digest.FromString(alias).String()] = []byte(d)
	path := "/v2/library/ubuntu/blobs/" + d
	for _, path := range []string{path, "/https://registry-1.docker.io" + path, "/" + alias + "?signature=temporary"} {
		for _, tc := range []struct {
			span, body, cr string
			code           int
		}{
			{"", "0123456789", "", 200}, {"bytes=3-8", "345678", "bytes 3-8/10", 206}, {"bytes=8-99", "89", "bytes 8-9/10", 206}, {"bytes=-3", "789", "bytes 7-9/10", 206}, {"bytes=9-", "9", "bytes 9-9/10", 206}, {"bytes=0-0", "0", "bytes 0-0/10", 206},
		} {
			w := request(m, "GET", path, tc.span)
			if w.Code != tc.code || w.Body.String() != tc.body || w.Header().Get("Content-Range") != tc.cr {
				t.Fatalf("%s %s: %d %s", path, tc.span, w.Code, w.Body.String())
			}
		}
	}
	for _, span := range []string{"bytes=10-", "bytes=3-1", "bytes=-", "bytes=0-1,4-5"} {
		if w := request(m, "GET", path, span); w.Code != 416 || w.Header().Get("Content-Range") != "bytes */10" {
			t.Fatal(w)
		}
	}
	delete(s, root+"chunks/2")
	if w := request(m, "HEAD", path, ""); w.Code != 200 || w.Body.Len() != 0 || w.Header().Get("Content-Length") != "10" {
		t.Fatal(w)
	}
	if w := request(m, "GET", path, "bytes=8-9"); w.Code != 503 {
		t.Fatal("missing generated metadata", w)
	}
}

func TestMixedOrigin(t *testing.T) {
	data := "0123456789"
	d := digest.FromString(data).String()
	path := "/v2/team/demo/blobs/" + d
	var requests []string
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/" {
			return
		}
		if r.URL.Path != path {
			t.Errorf("unexpected origin path %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		requests = append(requests, r.Header.Get("Range"))
		http.ServeContent(w, r, "data", time.Time{}, strings.NewReader(data))
	}))
	defer origin.Close()
	root := "blob/" + d + "/"
	s := objects{root + "info": []byte(fmt.Sprintf(`{"size":10,"chunkSize":4,"origin":"%s/team/demo"}`, origin.URL)), root + "chunks/0": []byte("0123"), root + "chunks/2": []byte("89")}
	m := newMirror(s, "example.com", 3*time.Second)
	w := request(m, "GET", "/https://example.com"+path, "bytes=2-8")
	if w.Code != 206 || w.Body.String() != "2345678" || fmt.Sprint(requests) != "[bytes=4-7]" {
		t.Fatalf("response=%v body=%s upstream=%v", w.Code, w.Body, requests)
	}
	if _, ok := s[root+"chunks/1"]; ok {
		t.Fatal("unexpected write back")
	}
}

func TestTruncatedStream(t *testing.T) {
	d := digest.FromString("abcdefgh").String()
	root := "blob/" + d + "/"
	m := newMirror(objects{root + "info": []byte(`{"size":8,"chunkSize":4}`), root + "chunks/0": []byte("abcd")}, "docker.io", time.Second)
	srv := httptest.NewServer(m)
	defer srv.Close()
	resp, err := srv.Client().Get(srv.URL + "/v2/demo/blobs/" + d)
	if err == nil {
		defer resp.Body.Close()
		_, err = io.ReadAll(resp.Body)
	}
	if err == nil {
		t.Fatal("missing tail reported success")
	}
}
