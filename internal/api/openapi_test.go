package api

import (
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/gorilla/mux"
	"go.yaml.in/yaml/v3"
)

// openAPISpecPath is docs/openapi.yaml relative to this package.
var openAPISpecPath = filepath.Join("..", "..", "docs", "openapi.yaml")

// openAPIMethods are the operation keys of an OpenAPI path item.
var openAPIMethods = map[string]bool{
	"get": true, "put": true, "post": true, "delete": true,
	"options": true, "head": true, "patch": true, "trace": true,
}

// registeredOperations returns "METHOD /path/template" for every route with a handler.
// A route without a method restriction (such as /health) counts as GET, the method the
// spec documents for it.
func registeredOperations(t *testing.T, r *mux.Router) map[string]bool {
	t.Helper()
	ops := map[string]bool{}
	err := r.Walk(func(route *mux.Route, _ *mux.Router, _ []*mux.Route) error {
		if route.GetHandler() == nil {
			return nil // a subrouter's path prefix, not an endpoint
		}
		tpl, err := route.GetPathTemplate()
		if err != nil {
			return err
		}
		methods, err := route.GetMethods()
		if err != nil {
			methods = []string{http.MethodGet}
		}
		for _, m := range methods {
			ops[strings.ToUpper(m)+" "+tpl] = true
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk router: %v", err)
	}
	return ops
}

// specOperations returns "METHOD /path" for every operation in the OpenAPI document.
func specOperations(t *testing.T, path string) map[string]bool {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var doc struct {
		OpenAPI string                            `yaml:"openapi"`
		Paths   map[string]map[string]interface{} `yaml:"paths"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	if !strings.HasPrefix(doc.OpenAPI, "3.") {
		t.Fatalf("%s: openapi version %q, want 3.x", path, doc.OpenAPI)
	}
	ops := map[string]bool{}
	for p, item := range doc.Paths {
		for key := range item {
			if openAPIMethods[key] {
				ops[strings.ToUpper(key)+" "+p] = true
			}
		}
	}
	return ops
}

// missing returns the keys of a that are not in b, sorted.
func missing(a, b map[string]bool) []string {
	var out []string
	for k := range a {
		if !b[k] {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// TestOpenAPISpecMatchesRoutes fails when a route is added, removed or renamed without
// updating docs/openapi.yaml, or the spec documents an operation the router lacks.
func TestOpenAPISpecMatchesRoutes(t *testing.T) {
	routes := registeredOperations(t, newTestAPI(&fakeStorage{}).router)
	spec := specOperations(t, openAPISpecPath)

	if len(routes) == 0 {
		t.Fatal("router has no routes")
	}
	for _, op := range missing(routes, spec) {
		t.Errorf("route %s is not documented in docs/openapi.yaml", op)
	}
	for _, op := range missing(spec, routes) {
		t.Errorf("docs/openapi.yaml documents %s, but no such route is registered", op)
	}
}
