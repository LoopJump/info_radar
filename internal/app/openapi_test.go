package app_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestOpenAPIMatchesRoutes(t *testing.T) {
	raw, err := os.ReadFile("../../design/contracts/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		OpenAPI string                                `json:"openapi"`
		Paths   map[string]map[string]json.RawMessage `json:"paths"`
		Comp    struct {
			Schemas map[string]json.RawMessage `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(doc.OpenAPI, "3.") {
		t.Fatalf("unexpected openapi version %q", doc.OpenAPI)
	}
	expected := map[string][]string{
		"/healthz":                          {"get"},
		"/home":                             {"get"},
		"/editions":                         {"get"},
		"/editions/{id}/versions":           {"get"},
		"/editions/{id}/versions/{version}": {"get"},
		"/session":                          {"get", "post", "delete"},
		"/topics":                           {"get", "post"},
		"/topics/{id}":                      {"patch"},
		"/topic-drafts":                     {"post"},
		"/sources/preview":                  {"post"},
		"/sources":                          {"get"},
		"/topics/{id}/subscriptions":        {"post"},
		"/subscriptions/{id}":               {"patch"},
		"/schedules":                        {"get"},
		"/schedules/{id}":                   {"put"},
		"/runs":                             {"get", "post"},
		"/runs/{id}":                        {"get"},
		"/runs/{id}/retry":                  {"post"},
		"/feed":                             {"get"},
		"/articles/{id}":                    {"get"},
		"/articles/{id}/state":              {"patch"},
		"/usage":                            {"get"},
		"/providers":                        {"get"},
		"/providers/{id}":                   {"put"},
		"/providers/{id}/test":              {"post"},
		"/developer/session":                {"post", "delete"},
		"/steps/{id}/diagnostics":           {"get"},
		"/steps/{id}/replay":                {"post"},
		"/changes":                          {"get"},
		"/changes/{id}/rollback":            {"post"},
		"/config/export":                    {"get"},
		"/config/import/preview":            {"post"},
		"/config/import/commit":             {"post"},
		"/events":                           {"get"},
		"/filtered":                         {"get"},
		"/filtered/{id}/restore":            {"post"},
		"/sources/{id}/rules":               {"get", "post"},
		"/sources/{id}/rules/preview":       {"post"},
		"/sources/{id}/rules/repair":        {"post"},
		"/sources/{id}/rules/rollback":      {"post"},
		"/source-candidates":                {"get"},
		"/source-candidates/{id}":           {"patch"},
		"/source-candidates/{id}/subscribe": {"post"},
		"/schedules/preview":                {"post"},
		"/search":                           {"get"},
		"/articles/{id}/analysis":           {"post"},
		"/feedback":                         {"post"},
		"/feedback/{id}/revoke":             {"post"},
		"/preferences":                      {"get", "patch"},
		"/preferences/rebuild":              {"post"},
		"/preferences/reset":                {"post"},
		"/preferences/rollback":             {"post"},
	}
	if len(doc.Paths) != len(expected) {
		t.Fatalf("openapi paths=%d want=%d", len(doc.Paths), len(expected))
	}
	for path, methods := range expected {
		ops, ok := doc.Paths[path]
		if !ok {
			t.Fatalf("openapi missing path %s", path)
		}
		if len(ops) != len(methods) {
			t.Fatalf("%s methods=%d want=%d", path, len(ops), len(methods))
		}
		for _, method := range methods {
			op, ok := ops[method]
			if !ok {
				t.Fatalf("openapi missing %s %s", strings.ToUpper(method), path)
			}
			var meta struct {
				OperationID string                     `json:"operationId"`
				Responses   map[string]json.RawMessage `json:"responses"`
			}
			if err := json.Unmarshal(op, &meta); err != nil {
				t.Fatal(err)
			}
			if meta.OperationID == "" || len(meta.Responses) == 0 {
				t.Fatalf("%s %s missing operationId or responses", strings.ToUpper(method), path)
			}
		}
	}
	var refs []string
	collectRefs(raw, &refs)
	for _, ref := range refs {
		if !strings.HasPrefix(ref, "#/") {
			continue
		}
		parts := strings.Split(strings.TrimPrefix(ref, "#/"), "/")
		if len(parts) == 2 && parts[0] == "components" && parts[1] == "schemas" {
			continue
		}
		if len(parts) == 3 && parts[0] == "components" && parts[1] == "schemas" {
			if _, ok := doc.Comp.Schemas[parts[2]]; !ok {
				t.Fatalf("openapi dangling ref %s", ref)
			}
		}
	}
}

func collectRefs(raw []byte, out *[]string) {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return
	}
	var walk func(any)
	walk = func(x any) {
		switch y := x.(type) {
		case map[string]any:
			for k, val := range y {
				if k == "$ref" {
					if s, ok := val.(string); ok {
						*out = append(*out, s)
					}
				}
				walk(val)
			}
		case []any:
			for _, val := range y {
				walk(val)
			}
		}
	}
	walk(v)
}
