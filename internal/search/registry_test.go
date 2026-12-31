package search

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func resp(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
}

func keyFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(p, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestBraveProvider(t *testing.T) {
	b := NewBrave(keyFile(t, "brave-secret"))
	b.Client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "api.search.brave.com" || r.URL.Query().Get("q") != "database" {
			t.Fatalf("unexpected request %s", r.URL.String())
		}
		if r.Header.Get("X-Subscription-Token") != "brave-secret" {
			t.Fatal("missing auth header")
		}
		return resp(200, `{"web":{"results":[{"title":"DB <b>Paper</b>","url":"https://example.org/p?utm_source=x","description":"Snippet <b>text</b>","meta_url":{"hostname":"example.org"}}]}}`), nil
	})}
	if !b.Configured() {
		t.Fatal("configured provider reported unavailable")
	}
	out, err := b.Search(context.Background(), "database", Window{})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Items) != 1 || out.Items[0].URL != "https://example.org/p" || out.Items[0].Title != "DB Paper" || out.Items[0].Snippet != "Snippet text" {
		t.Fatalf("unexpected response %#v", out)
	}
}

func TestTavilyProviderAndMissingKey(t *testing.T) {
	tv := NewTavily(keyFile(t, "tavily-secret"))
	tv.Client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != "POST" || r.URL.Host != "api.tavily.com" {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
		}
		raw, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(raw), `"query":"storage"`) {
			t.Fatalf("missing query body")
		}
		return resp(200, `{"results":[{"title":"Storage Paper","url":"https://example.org/s","content":"Evidence","published_date":"2026-12-20"}]}`), nil
	})}
	out, err := tv.Search(context.Background(), "storage", Window{})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Items) != 1 || out.Items[0].URL != "https://example.org/s" || out.Items[0].Published == nil {
		t.Fatalf("unexpected response %#v", out)
	}
	missing := NewBrave("")
	if missing.Configured() {
		t.Fatal("empty key file reported configured")
	}
	missing.Client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		t.Fatal("unconfigured provider made network call")
		return nil, nil
	})}
	if _, err := missing.Search(context.Background(), "x", Window{}); err == nil {
		t.Fatal("unconfigured provider call succeeded")
	}
}

func TestRegistry(t *testing.T) {
	r := NewRegistry()
	r.Register(NewBrave(""))
	r.Register(NewTavily(""))
	if names := r.Names(); len(names) != 2 || names[0] != "brave" || names[1] != "tavily" {
		t.Fatalf("unexpected names %v", names)
	}
	if _, ok := r.Get("missing"); ok {
		t.Fatal("unknown provider found")
	}
}
