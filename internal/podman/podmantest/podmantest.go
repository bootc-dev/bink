// SPDX-FileCopyrightText: 2026 The bink Authors
// SPDX-License-Identifier: Apache-2.0

// Package podmantest provides a fake podman REST API server for unit tests of
// code built on internal/podman.
package podmantest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// Handler serves one libpod request. name is the resource the request targets
// (a container, network, image...), empty for collection requests such as
// listing containers or creating a volume.
type Handler func(w http.ResponseWriter, r *http.Request, name string)

type route struct {
	method   string
	resource string
	action   string
	handler  Handler
}

// Server is a fake podman API. Requests without a registered route get a 404.
type Server struct {
	mu     sync.Mutex
	routes []route
}

// libpod path segments that name an operation and not a resource.
var actions = map[string]bool{
	"json":       true,
	"exists":     true,
	"create":     true,
	"start":      true,
	"stop":       true,
	"connect":    true,
	"disconnect": true,
}

// New starts a fake podman API and points CONTAINER_HOST at it for the test.
// Handlers run one at a time, so they may share state without locking.
func New(t *testing.T) *Server {
	t.Helper()
	s := &Server{}
	srv := httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(srv.Close)
	t.Setenv("CONTAINER_HOST", "tcp://"+strings.TrimPrefix(srv.URL, "http://"))
	return s
}

// Handle registers a handler for a libpod request. resource is the API
// collection ("containers", "networks", "images", "volumes") and action the
// operation ("json", "exists", "connect"...), or empty for a bare request on
// the resource such as a container removal. An empty method matches any. Routes
// are tried in registration order.
func (s *Server) Handle(method, resource, action string, h Handler) {
	s.routes = append(s.routes, route{method, resource, action, h})
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if strings.HasSuffix(r.URL.Path, "/_ping") {
		w.Header().Set("Libpod-API-Version", "5.5.2")
		return
	}

	resource, name, action := parsePath(r.URL.Path)
	for _, rt := range s.routes {
		if rt.resource == resource && rt.action == action && (rt.method == "" || rt.method == r.Method) {
			rt.handler(w, r, name)
			return
		}
	}
	w.WriteHeader(http.StatusNotFound)
}

// parsePath splits /<version>/libpod/<resource>/<name>/<action>. Image names
// can contain slashes, so the name is everything between resource and action.
func parsePath(path string) (resource, name, action string) {
	segs := strings.Split(strings.Trim(path, "/"), "/")
	for i, seg := range segs {
		if seg == "libpod" {
			segs = segs[i+1:]
			break
		}
	}
	if len(segs) == 0 {
		return "", "", ""
	}
	resource, rest := segs[0], segs[1:]
	if n := len(rest); n > 0 && actions[rest[n-1]] {
		action, rest = rest[n-1], rest[:n-1]
	}
	return resource, strings.Join(rest, "/"), action
}

// JSON writes v as a JSON response body.
func JSON(w http.ResponseWriter, v any) {
	_ = json.NewEncoder(w).Encode(v)
}

// NoContent writes an empty 204, as podman does for a successful exists check.
func NoContent(w http.ResponseWriter) {
	w.WriteHeader(http.StatusNoContent)
}

// NotFound writes a 404, as podman does for an unknown resource.
func NotFound(w http.ResponseWriter) {
	w.WriteHeader(http.StatusNotFound)
}

// Inspect builds a container inspect response. networks maps each attached
// network to the container's address on it; a stopped container stays attached
// with an empty address.
func Inspect(status string, networks map[string]string) map[string]any {
	nets := map[string]any{}
	for name, ip := range networks {
		nets[name] = map[string]any{"IPAddress": ip}
	}
	return map[string]any{
		"State":           map[string]any{"Status": status},
		"NetworkSettings": map[string]any{"Networks": nets},
	}
}
