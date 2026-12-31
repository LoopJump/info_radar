package model

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestDeepSeek(t *testing.T) {
	path := t.TempDir() + "/key"
	if err := os.WriteFile(path, []byte("test-key"), 0600); err != nil {
		t.Fatal(err)
	}
	d := NewDeepSeek(path, "test-model")
	d.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Fatal("missing auth")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"model":"test-model","choices":[{"message":{"content":"{\"ok\":true}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":12,"completion_tokens":3}}`))}, nil
	})
	got, err := d.Complete(context.Background(), "JSON", map[string]string{"title": "sample"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Usage == nil || got.Usage.Prompt == nil || *got.Usage.Prompt != 12 || got.Usage.CacheHit != nil {
		t.Fatal("usage semantics changed")
	}
	d.client.Transport = roundTrip(func(*http.Request) (*http.Response, error) { return nil, errors.New("secret input must not leak") })
	_, err = d.Complete(context.Background(), "JSON", nil)
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatal("unsafe error")
	}
	_, err = NewDeepSeek("", "").Complete(context.Background(), "", nil)
	if !errors.Is(err, ErrNotConfigured) {
		t.Fatal(err)
	}
}
