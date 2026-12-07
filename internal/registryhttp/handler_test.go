package registryhttp_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/MisaKokoro/image-mirror/internal/catalog"
	"github.com/MisaKokoro/image-mirror/internal/objectstore"
	"github.com/MisaKokoro/image-mirror/internal/registryhttp"
	"github.com/MisaKokoro/image-mirror/internal/upstream"
	"github.com/opencontainers/go-digest"
)

type objects map[string][]byte

func (s objects) Get(_ context.Context, k string) ([]byte, error) {
	relative, valid := strings.CutPrefix(k, catalog.LayoutRoot)
	if !valid {
		return nil, fmt.Errorf("unversioned object key %q", k)
	}
	b, ok := s[relative]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return b, nil
}

func (s objects) GetRange(ctx context.Context, key string, offset, length int64) ([]byte, error) {
	data, err := s.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	if offset < 0 || length < 0 || length > int64(len(data)) || offset > int64(len(data))-length {
		return nil, io.ErrUnexpectedEOF
	}
	return data[offset : offset+length], nil
}

func (s objects) Size(ctx context.Context, key string) (int64, error) {
	b, err := s.Get(ctx, key)
	return int64(len(b)), err
}

func newMirror(s objects, timeout time.Duration) http.Handler {
	return registryhttp.New(catalog.New(s, 4, timeout, upstream.Open, 32), upstream.DownloadClient(timeout))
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
	m := newMirror(s, time.Second)
	for _, path := range []string{"/v2/library/ubuntu/manifests/latest?ns=docker.io", "/v2/library/ubuntu/manifests/" + d + "?ns=docker.io"} {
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
	for _, path := range []string{
		"/v2/library/ubuntu/manifests/latest", "/v2/library/ubuntu/manifests/latest?ns=",
		"/v2/library/ubuntu/manifests/latest?ns=a&ns=b", "/v2/library/ubuntu/manifests/latest?ns=bad%2Fhost",
		"/v2/ubuntu/manifests/latest?ns=docker.io",
	} {
		if w := request(m, "GET", path, ""); w.Code != 400 || !strings.Contains(w.Body.String(), "NAME_INVALID") {
			t.Fatal(path, w)
		}
	}
	other := []byte(`{"schemaVersion":2,"layers":[]}`)
	otherDigest := digest.FromBytes(other).String()
	s["ref/registry.lan:5000/library/ubuntu:latest"] = []byte(otherDigest)
	s["manifest/"+otherDigest] = other
	if w := request(m, "GET", "/v2/library/ubuntu/manifests/latest?ns=registry.lan:5000", ""); w.Code != 200 || !bytes.Equal(w.Body.Bytes(), other) {
		t.Fatal(w)
	}
	s["manifest/"+d] = []byte("{}")
	if request(m, "GET", "/v2/library/ubuntu/manifests/latest?ns=docker.io", "").Code != 404 {
		t.Fatal("accepted corrupt manifest")
	}
}

type failedStore struct{ objects }

func (failedStore) Get(context.Context, string) ([]byte, error) { return nil, context.DeadlineExceeded }
func (failedStore) Size(context.Context, string) (int64, error) { return 0, context.DeadlineExceeded }
func TestManifestStoreFailure(t *testing.T) {
	m := registryhttp.New(catalog.New(failedStore{}, 4, time.Second, nil, 32), nil)
	for _, ref := range []string{"latest", digest.FromString("manifest").String()} {
		for _, method := range []string{"GET", "HEAD"} {
			w := request(m, method, "/v2/team/demo/manifests/"+ref+"?ns=registry.example", "")
			if w.Code != 404 || (method == "HEAD" && w.Body.Len() != 0) || (method == "GET" && !strings.Contains(w.Body.String(), "MANIFEST_UNKNOWN")) {
				t.Fatal(method, ref, w)
			}
		}
	}
}

func TestBlobRanges(t *testing.T) {
	d := digest.FromString("0123456789").String()
	root := "blob/" + d + "/"
	s := objects{root + "info": []byte(`{"size":10,"chunkSize":4}`), root + "chunks/4/0": []byte("0123"), root + "chunks/4/1": []byte("4567"), root + "chunks/4/2": []byte("89")}
	s["meta/"+d] = []byte("0123456789")
	m := newMirror(s, time.Second)
	alias := "https://storage.example/opaque%20file"
	s["url/"+digest.FromString(alias).String()] = []byte(d)
	path := "/v2/library/ubuntu/blobs/" + d
	for _, oldPath := range []string{"/http://registry.example" + path, "/https://registry-1.docker.io" + path, "/" + alias + "?signature=temporary"} {
		for _, method := range []string{"GET", "HEAD"} {
			if w := request(m, method, oldPath, "bytes=0-0"); w.Code != http.StatusNotFound {
				t.Fatalf("%s %s: got %d, want 404", method, oldPath, w.Code)
			}
		}
	}
	for _, path := range []string{path + "?ns=docker.io", "/accelerator/https://registry-1.docker.io" + path, "/accelerator/" + alias + "?signature=temporary"} {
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
	path += "?ns=docker.io"
	for _, span := range []string{"bytes=10-", "bytes=3-1", "bytes=-", "bytes=0-1,4-5"} {
		if w := request(m, "GET", path, span); w.Code != 416 || w.Header().Get("Content-Range") != "bytes */10" {
			t.Fatal(w)
		}
	}
	delete(s, root+"chunks/4/2")
	if w := request(m, "HEAD", path, ""); w.Code != 200 || w.Body.Len() != 0 || w.Header().Get("Content-Length") != "10" {
		t.Fatal(w)
	}
	delete(s, "meta/"+d)
	if w := request(m, "GET", path, "bytes=8-9"); w.Code != 404 {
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
	s := objects{root + "info": []byte(fmt.Sprintf(`{"size":10,"chunkSize":4,"origin":"%s/team/demo"}`, origin.URL)), root + "chunks/4/0": []byte("0123"), root + "chunks/4/2": []byte("89")}
	m := newMirror(s, 3*time.Second)
	w := request(m, "GET", "/accelerator/"+origin.URL+path, "bytes=2-8")
	if w.Code != 206 || w.Body.String() != "2345678" || fmt.Sprint(requests) != "[bytes=4-7]" {
		t.Fatalf("response=%v body=%s upstream=%v", w.Code, w.Body, requests)
	}
	if _, ok := s[root+"chunks/4/1"]; ok {
		t.Fatal("unexpected write back")
	}
}

func TestTruncatedStream(t *testing.T) {
	d := digest.FromString("abcdefgh").String()
	root := "blob/" + d + "/"
	m := registryhttp.New(catalog.New(objects{root + "info": []byte(`{"size":8,"chunkSize":4}`), root + "chunks/4/0": []byte("abcd")}, 4, time.Second, nil, 32), nil)
	srv := httptest.NewServer(m)
	defer srv.Close()
	resp, err := srv.Client().Get(srv.URL + "/accelerator/https://docker.io/v2/library/demo/blobs/" + d)
	if err == nil {
		defer resp.Body.Close()
		_, err = io.ReadAll(resp.Body)
	}
	if err == nil {
		t.Fatal("missing tail reported success")
	}
}

func TestSharedBlobUsesRequestRepository(t *testing.T) {
	const data = "abcd"
	d := digest.FromString(data).String()
	s := objects{"blob/" + d + "/info": []byte(`{"size":4,"chunkSize":4}`)}
	var m http.Handler
	path := "/v2/team/demo/blobs/" + d
	for i := 0; i < 2; i++ {
		calls := make(chan string, 2)
		origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v2/" {
				return
			}
			calls <- r.URL.Path
			http.ServeContent(w, r, "blob", time.Time{}, strings.NewReader(data))
		}))
		defer origin.Close()

		m = newMirror(s, time.Second)
		alias := fmt.Sprintf("%s/object%d", origin.URL, i)
		s["url/"+digest.FromString(alias).String()] = []byte(fmt.Sprintf(`{"digest":%q,"sourceRepositoryURL":%q}`, d, origin.URL+"/team/demo"))
		for _, target := range []string{"/accelerator/" + origin.URL + path, "/accelerator/" + alias} {
			w := request(m, "GET", target, "bytes=1-2")
			if w.Code != 206 || w.Body.String() != "bc" {
				t.Fatal(target, w)
			}
			select {
			case p := <-calls:
				if "/accelerator/"+origin.URL+p != target {
					t.Fatal(p)
				}
			default:
				t.Fatal("wrong origin for", target)
			}
		}
	}
	if w := request(m, "GET", path+"?ns=unknown.example", "bytes=1-2"); w.Code != 404 {
		t.Fatal(w)
	}
}

func TestIndependentChunkLayouts(t *testing.T) {
	d := digest.FromString("0123456789").String()
	root := "blob/" + d + "/"
	s := objects{root + "info": []byte(`{"size":10,"chunkSize":8}`)}
	s[root+"chunks/4/1"] = []byte("4567")
	s[root+"chunks/8/1"] = []byte("89")
	w := request(newMirror(s, time.Second), "GET", "/accelerator/https://docker.io/v2/library/demo/blobs/"+d, "bytes=4-6")
	if w.Code != 206 || w.Body.String() != "456" {
		t.Fatal(w.Code, w.Body)
	}
}

func TestMissingBlobLayout(t *testing.T) {
	const data = "0123456789"
	d := digest.FromString(data).String()
	path := "/v2/team/demo/blobs/" + d
	var requests []string
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/" {
			return
		}
		requests = append(requests, r.Method+" "+r.Header.Get("Range"))
		http.ServeContent(w, r, "blob", time.Time{}, strings.NewReader(data))
	}))
	defer origin.Close()
	s := objects{}
	m := newMirror(s, time.Second)
	target := "/accelerator/" + origin.URL + path
	w := request(m, "GET", target, "bytes=-4")
	if w.Code != 206 || w.Body.String() != "6789" || w.Header().Get("Content-Range") != "bytes 6-9/10" ||
		fmt.Sprint(requests) != "[HEAD  GET bytes=6-9]" {
		t.Fatal(w, requests)
	}
	requests = nil
	if w := request(m, "GET", path+"?ns="+strings.TrimPrefix(origin.URL, "http://"), "bytes=0-3"); w.Code != 404 {
		t.Fatal(w)
	}
	if len(requests) != 0 {
		t.Fatal("metadata miss contacted registry", requests)
	}
}

type slowMetadataWriter struct {
	*httptest.ResponseRecorder
	started chan struct{}
	resume  chan struct{}
}

func (w *slowMetadataWriter) Write(p []byte) (int, error) {
	close(w.started)
	<-w.resume
	return w.ResponseRecorder.Write(p)
}

func TestConfigGetDuringMetadataWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		meta, config := []byte("turboOCI metadata"), []byte("image config")
		md, cd := digest.FromBytes(meta).String(), digest.FromBytes(config).String()
		m := newMirror(objects{"meta/" + md: meta, "meta/" + cd: config}, time.Second)
		path := func(d string) string { return "/v2/team/demo/blobs/" + d + "?ns=registry.example" }
		slow := &slowMetadataWriter{httptest.NewRecorder(), make(chan struct{}), make(chan struct{})}
		defer close(slow.resume)
		go m.ServeHTTP(slow, httptest.NewRequest(http.MethodGet, path(md), nil))
		<-slow.started

		result := make(chan *httptest.ResponseRecorder, 1)
		go func() { result <- request(m, http.MethodGet, path(cd), "") }()
		synctest.Wait()
		select {
		case w := <-result:
			if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), config) {
				t.Fatalf("config response: %d %q", w.Code, w.Body.Bytes())
			}
		default:
			t.Fatal("config GET blocked by slow metadata response")
		}
	})
}

type sizeOnly struct{ objects }

func (s sizeOnly) Get(context.Context, string) ([]byte, error) {
	panic("HEAD must not transfer the metadata object")
}

func TestMetadataHeadAndIntegrity(t *testing.T) {
	d := digest.FromString("config").String()
	path := "/v2/team/demo/blobs/" + d + "?ns=registry.example"
	s := objects{"meta/" + d: []byte("config")}
	head := registryhttp.New(catalog.New(sizeOnly{s}, 4, time.Second, nil, 32), nil)
	if w := request(head, "HEAD", path, ""); w.Code != 200 || w.Header().Get("Content-Length") != "6" || w.Body.Len() != 0 {
		t.Fatal(w)
	}
	s["meta/"+d] = []byte("broken")
	if w := request(newMirror(s, time.Second), "GET", path, ""); w.Code != 503 {
		t.Fatal("served corrupt metadata", w)
	}
}

func TestDownloadUsesExactTarget(t *testing.T) {
	const data = "0123456789"
	d := digest.FromString(data).String()
	const query = "token=a%2Bb&x=1&x=2"
	requests := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("unexpected credentials")
		}
		requests <- r.RequestURI + " " + r.Header.Get("Range")
		http.ServeContent(w, r, "blob", time.Time{}, strings.NewReader(data))
	}))
	defer srv.Close()
	root := "blob/" + d + "/"
	store := objects{root + "info": []byte(`{"size":10,"sourceRepositoryURL":"https://ignored.invalid/repo"}`), root + "chunks/4/0": []byte("0123"), root + "chunks/4/2": []byte("89")}
	path := "/object%2Ftest"
	target := srv.URL + path
	m := newMirror(store, time.Second)
	for _, mapped := range []bool{false, true} {
		wanted := "bytes=2-8"
		if mapped {
			store["url/"+digest.FromString(target).String()] = []byte(fmt.Sprintf(`{"digest":%q,"sourceRepositoryURL":"https://ignored.invalid/repo"}`, d))
			wanted = "bytes=4-7"
		}
		w := request(m, "GET", "/accelerator/"+target+"?"+query, "bytes=2-8")
		if w.Code != 206 || w.Body.String() != "2345678" || w.Header().Get("Content-Range") != "bytes 2-8/10" {
			t.Fatal(w)
		}
		select {
		case got := <-requests:
			if got != path+"?"+query+" "+wanted {
				t.Fatal(got)
			}
		default:
			t.Fatal("no download")
		}
	}
	w := request(m, "GET", "/accelerator/https://cdn.registry.k8s.io/containers/images/"+d+"?rid=test", "bytes=0-1")
	if w.Code != 206 || w.Body.String() != "01" {
		t.Fatal(w)
	}
}

func TestDockerCloudFrontLayer(t *testing.T) {
	d := digest.FromString("abcdefgh")
	hex := d.Encoded()
	prefix := "/registry-v2/docker/registry/v2/blobs/sha256/"
	host := "production.cloudfront.docker.com"
	path := prefix + hex[:2] + "/" + hex + "/data"
	root := "blob/" + d.String() + "/"
	s := objects{root + "info": []byte(`{"size":8}`), root + "chunks/4/0": []byte("abcd"), root + "chunks/4/1": []byte("efgh")}
	m := registryhttp.New(catalog.New(s, 4, time.Second, nil, 32), nil)
	for _, origin := range []string{"https://" + host, "https://" + host + ":443"} {
		w := request(m, "GET", "/accelerator/"+origin+path+"?Signature=test", "bytes=3-5")
		if w.Code != 206 || w.Body.String() != "def" {
			t.Fatal(w)
		}
	}
	for _, target := range []string{
		"https://another.example" + path, "https://" + host + ":444" + path,
		"https://" + host + prefix + "zz/" + hex + "/data", "https://" + host + path + "/other",
		"https://" + host + "/download?digest=" + d.String(), "http://" + host + path,
	} {
		if w := request(m, "GET", "/accelerator/"+target, "bytes=3-5"); w.Code != 404 {
			t.Fatal(target, w)
		}
	}
}

// Fail if a whole-layer GET sneaks into a bounded range read.
type rangeOnly struct {
	objects
	spans [][2]int64
}

func (s *rangeOnly) Get(ctx context.Context, key string) ([]byte, error) {
	if strings.HasSuffix(key, "/data") {
		panic("full layer GET")
	}
	return s.objects.Get(ctx, key)
}
func (s *rangeOnly) GetRange(ctx context.Context, key string, offset, length int64) ([]byte, error) {
	s.spans = append(s.spans, [2]int64{offset, length})
	return s.objects.GetRange(ctx, key, offset, length)
}
func TestWholeLayerRangesAndEviction(t *testing.T) {
	data := "0123456789"
	d := digest.FromString(data).String()
	key := "blob/" + d + "/data"
	store := &rangeOnly{objects: objects{key: []byte(data)}}
	var originRanges []string
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/" {
			return
		}
		if r.Method == "GET" {
			originRanges = append(originRanges, r.Header.Get("Range"))
		}
		http.ServeContent(w, r, "layer", time.Time{}, strings.NewReader(data))
	}))
	defer origin.Close()
	m := registryhttp.New(catalog.New(store, 4, time.Second, upstream.Open, 32), upstream.DownloadClient(time.Second))
	target := "/accelerator/" + origin.URL + "/v2/team/demo/blobs/" + d
	w := request(m, "GET", target, "bytes=3-8")
	if w.Code != 206 || w.Body.String() != "345678" || !slices.Equal(store.spans, [][2]int64{{3, 6}}) || len(originRanges) != 0 {
		t.Fatal(w.Code, w.Body.String(), store.spans, originRanges)
	}
	delete(store.objects, key)
	w = request(m, "GET", target, "bytes=-7")
	if w.Code != 206 || w.Body.String() != "3456789" || w.Header().Get("Content-Range") != "bytes 3-9/10" || fmt.Sprint(originRanges) != "[bytes=3-9]" {
		t.Fatal(w, originRanges)
	}
}

func TestWholeLayerRangeExceedsWorkerBuffer(t *testing.T) {
	const capacity = objectstore.MaxChunkSize
	data := make([]byte, capacity+8)
	data[capacity+3] = 1
	d := digest.FromBytes(data).String()
	store := &rangeOnly{objects: objects{"blob/" + d + "/data": data}}
	m := registryhttp.New(catalog.New(store, 256<<10, time.Second, nil, 0), nil)
	target := "/accelerator/https://registry.example/v2/team/repo/blobs/" + d
	w := request(m, "GET", target, fmt.Sprintf("bytes=3-%d", capacity+3))
	if w.Code != http.StatusPartialContent || !bytes.Equal(w.Body.Bytes(), data[3:capacity+4]) {
		t.Fatalf("status %d, returned %d bytes", w.Code, w.Body.Len())
	}
	if !slices.Equal(store.spans, [][2]int64{{3, capacity}, {3 + capacity, 1}}) {
		t.Fatalf("unexpected SDK reads %v", store.spans)
	}
}
