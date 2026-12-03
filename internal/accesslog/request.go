// Package accesslog correlates storage and origin operations with the HTTP route.
package accesslog

import (
	"context"
	"net/http"
	"net/url"
	"sync/atomic"

	"k8s.io/klog/v2"
)

var sequence atomic.Uint64

func WithRequest(r *http.Request, client string) *http.Request {
	logger := klog.FromContext(r.Context()).WithValues("request_id", sequence.Add(1), "client", client, "method", r.Method)
	if span := r.Header.Get("Range"); span != "" {
		logger = logger.WithValues("request_range", span)
	}
	return r.WithContext(klog.NewContext(r.Context(), logger))
}

// Signed download URLs can carry credentials in both the path and the query.
func Origin(ctx context.Context, reason, target, key, span string) klog.Logger {
	host := ""
	if u, err := url.Parse(target); err == nil {
		host = u.Host
	}
	logger := klog.FromContext(ctx).WithValues("reason", reason, "origin_host", host)
	if span != "" {
		logger = logger.WithValues("range", span)
	}
	return logger.WithValues("key", key)
}
