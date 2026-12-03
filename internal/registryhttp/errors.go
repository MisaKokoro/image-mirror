package registryhttp

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"

	"k8s.io/klog/v2"
)

func fail(w http.ResponseWriter, r *http.Request, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if r.Method != "HEAD" {
		_ = json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]string{{"code": code, "message": http.StatusText(status)}}})
	}
}

func readError(w http.ResponseWriter, r *http.Request, err error, missing string) {
	if errors.Is(err, fs.ErrNotExist) {
		fail(w, r, 404, missing)
		return
	}
	klog.FromContext(r.Context()).Error(err, "object_read_failed")
	fail(w, r, 503, "UNAVAILABLE")
}
