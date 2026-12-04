package registryhttp_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/MisaKokoro/image-mirror/internal/catalog"
	"github.com/MisaKokoro/image-mirror/internal/registryhttp"
	"github.com/MisaKokoro/image-mirror/internal/upstream"
	"github.com/opencontainers/go-digest"
	"k8s.io/klog/v2"
)

func TestStorageAndOriginLogs(t *testing.T) {
	var output bytes.Buffer
	state := klog.CaptureState()
	defer state.Restore()
	klog.LogToStderr(false)
	klog.SetOutput(&output)

	const data = "abcd"
	d := digest.FromString(data).String()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v2/" {
			return
		}
		http.ServeContent(w, r, "blob", time.Time{}, strings.NewReader(data))
	}))
	defer origin.Close()
	objects := objects{"meta/" + d: []byte(data), "blob/" + d + "/info": []byte(`{"size":4}`)}
	repo := catalog.New(objects, 4, time.Second, upstream.Open, 32)
	handler := registryhttp.New(repo, upstream.DownloadClient(time.Second))
	path := "/v2/team/image/blobs/" + d
	location := regexp.MustCompile(` ([a-z_]+\.go:[0-9]+)\] "(mooncake_read|mooncake_result)".* key="([^"]+)"`)
	check := func(method, target, span string, status int, want ...string) {
		t.Helper()
		output.Reset()
		if w := request(handler, method, target, span); w.Code != status {
			t.Fatalf("status %d, want %d", w.Code, status)
		}
		klog.Flush()
		logs := output.String()
		if strings.Contains(logs, "elapsed=") {
			t.Errorf("unexpected read duration in %s", logs)
		}
		sources := make(map[string]string)
		for _, match := range location.FindAllStringSubmatch(logs, -1) {
			site, event, key := match[1], match[2], match[3]
			file := "repository.go"
			switch {
			case strings.HasSuffix(key, "/info") || strings.HasSuffix(key, "/data"):
				file = "blob_info.go"
			case strings.Contains(key, "/chunks/"):
				file = "blob.go"
			}
			if !strings.HasPrefix(site, file+":") {
				t.Errorf("%s for %s came from %s, want %s", event, key, site, file)
			}
			if event == "mooncake_read" {
				sources[key] = site
			} else if sources[key] != site {
				t.Errorf("read and result for %s have different callers: %s and %s", key, sources[key], site)
			}
		}
		for _, part := range want {
			if !strings.Contains(logs, part) {
				t.Errorf("missing %q in %s", part, logs)
			}
		}
		if strings.Contains(logs, "private-token") {
			t.Errorf("leaked signed URL: %s", logs)
		}
	}
	check("HEAD", path+"?ns=registry.example", "", 200, "repository.go:", `client="docker"`, `op="size"`, `key="image-mirror/v1/meta/`+d, `result="hit"`)
	check("GET", "/accelerator/"+origin.URL+path+"?signature=private-token", "bytes=1-2", 206,
		"request_id=", `client="overlaybd"`, `result="miss"`, `key="image-mirror/v1/blob/`+d+"/chunks/4/0",
		`"origin_start"`, `reason="chunk_missing"`, ` range="bytes=1-2"`, "upstream_status=206", `"origin_result"`, `result="ok"`, "bytes=2")
	check("HEAD", "/accelerator/"+origin.URL+path, "", 200, `"blob_info_cache"`, `result="hit"`)
	if strings.Contains(output.String(), "mooncake_read") {
		t.Fatal("cache hit logged as a storage read")
	}
	check("GET", "/accelerator/"+origin.URL+"/private-token/file?sig=private-token", "bytes=1-2", 206, `reason="url_mapping_missing"`, `key="image-mirror/v1/url/`, "upstream_status=206", `result="ok"`)
	check("GET", "/accelerator/"+origin.URL+"/private-token/file?sig=private-token", "bytes=99-100", 416, `reason="url_mapping_missing"`, "upstream_status=416", `result="error"`)
	check("HEAD", "/accelerator/"+origin.URL+"/v2/team/image/blobs/"+digest.FromString("second").String(), "", 200, `reason="info_missing"`, "upstream_status=200", `result="ok"`)
	check("HEAD", "/v2/team/image/manifests/latest?ns=registry.example", "", 404, `key="image-mirror/v1/ref/registry.example/team/image:latest`, `result="miss"`)
	if strings.Contains(output.String(), "origin_start") {
		t.Fatal("manifest miss logged as a mirror origin fetch")
	}
}
