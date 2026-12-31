package search

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"info-radar/internal/collector"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"
)

type Window struct {
	Start *time.Time
	End   *time.Time
}

type Result struct {
	Title     string     `json:"title"`
	URL       string     `json:"url"`
	Snippet   string     `json:"snippet"`
	Published *time.Time `json:"published_at,omitempty"`
	Source    string     `json:"source,omitempty"`
}

type Response struct {
	Provider      string
	Query         string
	Items         []Result
	Duration      time.Duration
	EstimatedCost *float64
	Currency      string
}

type Provider interface {
	Name() string
	Configured() bool
	Search(context.Context, string, Window) (Response, error)
}

type Registry struct {
	providers map[string]Provider
}

func NewRegistry() *Registry { return &Registry{providers: map[string]Provider{}} }
func (r *Registry) Register(p Provider) {
	if r != nil && p != nil {
		r.providers[p.Name()] = p
	}
}
func (r *Registry) Get(name string) (Provider, bool) {
	if r == nil {
		return nil, false
	}
	p, ok := r.providers[name]
	return p, ok
}
func (r *Registry) Names() []string {
	if r == nil {
		return []string{}
	}
	out := make([]string, 0, len(r.providers))
	for name := range r.providers {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func NewRegistryFromEnv() *Registry {
	r := NewRegistry()
	r.Register(NewBrave(os.Getenv("BRAVE_API_KEY_FILE")))
	r.Register(NewTavily(os.Getenv("TAVILY_API_KEY_FILE")))
	return r
}

type HTTPError struct {
	Status int
	After  time.Duration
}

func (e *HTTPError) Error() string             { return fmt.Sprintf("search_http_%d", e.Status) }
func (e *HTTPError) Retryable() bool           { return e.Status == 429 || e.Status == 408 || e.Status >= 500 }
func (e *HTTPError) RetryAfter() time.Duration { return e.After }

type Brave struct {
	KeyFile string
	Client  *http.Client
}

func NewBrave(keyFile string) *Brave {
	return &Brave{KeyFile: keyFile, Client: &http.Client{Timeout: 30 * time.Second}}
}
func (b *Brave) Name() string { return "brave" }
func (b *Brave) Configured() bool {
	if b.KeyFile == "" {
		return false
	}
	info, err := os.Stat(b.KeyFile)
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}
func (b *Brave) Search(ctx context.Context, query string, w Window) (Response, error) {
	resp := Response{Provider: b.Name(), Query: query}
	if !b.Configured() {
		return resp, errors.New("search_provider_not_configured")
	}
	key, err := os.ReadFile(b.KeyFile)
	if err != nil || strings.TrimSpace(string(key)) == "" {
		return resp, errors.New("search_provider_not_configured")
	}
	u, _ := url.Parse("https://api.search.brave.com/res/v1/web/search")
	q := u.Query()
	q.Set("q", query)
	q.Set("count", "20")
	q.Set("text_decorations", "false")
	q.Set("extra_snippets", "false")
	if f := braveFreshness(w); f != "" {
		q.Set("freshness", f)
	}
	u.RawQuery = q.Encode()
	req, _ := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Subscription-Token", strings.TrimSpace(string(key)))
	req.Header.Set("User-Agent", "InfoRadar/0.2")
	start := time.Now()
	httpResp, err := b.Client.Do(req)
	resp.Duration = time.Since(start)
	if err != nil {
		return resp, errors.New("search_request_failed")
	}
	defer httpResp.Body.Close()
	if httpResp.StatusCode != 200 {
		return resp, &HTTPError{Status: httpResp.StatusCode, After: retryAfter(httpResp.Header.Get("Retry-After"))}
	}
	raw, err := io.ReadAll(io.LimitReader(httpResp.Body, 4*1024*1024+1))
	if err != nil || len(raw) > 4*1024*1024 {
		return resp, errors.New("search_response_too_large")
	}
	var doc struct {
		Web struct {
			Results []struct {
				Title       string `json:"title"`
				URL         string `json:"url"`
				Description string `json:"description"`
				Age         string `json:"age"`
				PageAge     string `json:"page_age"`
				MetaURL     struct {
					Hostname string `json:"hostname"`
				} `json:"meta_url"`
			} `json:"results"`
		} `json:"web"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return resp, errors.New("invalid_search_response")
	}
	for _, item := range doc.Web.Results {
		canonical, err := collector.Canonical(item.URL)
		if err != nil {
			continue
		}
		source := item.MetaURL.Hostname
		if source == "" {
			if u, err := url.Parse(canonical); err == nil {
				source = u.Hostname()
			}
		}
		resp.Items = append(resp.Items, Result{Title: collector.Text(item.Title), URL: canonical, Snippet: collector.Text(item.Description), Published: parseSearchDate(item.PageAge), Source: source})
	}
	return resp, nil
}

func braveFreshness(w Window) string {
	if w.Start == nil && w.End == nil {
		return ""
	}
	start := time.Now().AddDate(0, 0, -7)
	end := time.Now()
	if w.Start != nil {
		start = *w.Start
	}
	if w.End != nil {
		end = *w.End
	}
	if end.Before(start) {
		return ""
	}
	if end.Sub(start) > 365*24*time.Hour {
		return "py"
	}
	return start.UTC().Format("2006-01-02") + "to" + end.UTC().Format("2006-01-02")
}

type Tavily struct {
	KeyFile string
	Client  *http.Client
}

func NewTavily(keyFile string) *Tavily {
	return &Tavily{KeyFile: keyFile, Client: &http.Client{Timeout: 60 * time.Second}}
}
func (t *Tavily) Name() string { return "tavily" }
func (t *Tavily) Configured() bool {
	if t.KeyFile == "" {
		return false
	}
	info, err := os.Stat(t.KeyFile)
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}
func (t *Tavily) Search(ctx context.Context, query string, w Window) (Response, error) {
	resp := Response{Provider: t.Name(), Query: query}
	if !t.Configured() {
		return resp, errors.New("search_provider_not_configured")
	}
	key, err := os.ReadFile(t.KeyFile)
	if err != nil || strings.TrimSpace(string(key)) == "" {
		return resp, errors.New("search_provider_not_configured")
	}
	body := map[string]any{"api_key": strings.TrimSpace(string(key)), "query": query, "max_results": 10, "search_depth": "basic", "include_answer": false}
	if w.Start != nil && w.End != nil {
		days := int(w.End.Sub(*w.Start).Hours() / 24)
		if days > 0 && days <= 365 {
			body["days"] = days
		}
	}
	rawBody, _ := json.Marshal(body)
	req, _ := http.NewRequestWithContext(ctx, "POST", "https://api.tavily.com/search", bytes.NewReader(rawBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "InfoRadar/0.2")
	start := time.Now()
	httpResp, err := t.Client.Do(req)
	resp.Duration = time.Since(start)
	if err != nil {
		return resp, errors.New("search_request_failed")
	}
	defer httpResp.Body.Close()
	if httpResp.StatusCode != 200 {
		return resp, &HTTPError{Status: httpResp.StatusCode, After: retryAfter(httpResp.Header.Get("Retry-After"))}
	}
	raw, err := io.ReadAll(io.LimitReader(httpResp.Body, 4*1024*1024+1))
	if err != nil || len(raw) > 4*1024*1024 {
		return resp, errors.New("search_response_too_large")
	}
	var doc struct {
		Results []struct {
			Title         string `json:"title"`
			URL           string `json:"url"`
			Content       string `json:"content"`
			PublishedDate string `json:"published_date"`
		} `json:"results"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return resp, errors.New("invalid_search_response")
	}
	for _, item := range doc.Results {
		canonical, err := collector.Canonical(item.URL)
		if err != nil {
			continue
		}
		source := ""
		if u, err := url.Parse(canonical); err == nil {
			source = u.Hostname()
		}
		resp.Items = append(resp.Items, Result{Title: collector.Text(item.Title), URL: canonical, Snippet: collector.Text(item.Content), Published: parseSearchDate(item.PublishedDate), Source: source})
	}
	return resp, nil
}

func parseSearchDate(raw string) *time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02", "2006-01-02T15:04:05"} {
		if t, err := time.Parse(layout, raw); err == nil {
			return &t
		}
	}
	return nil
}

func retryAfter(raw string) time.Duration {
	if raw == "" {
		return 0
	}
	if t, err := http.ParseTime(raw); err == nil && t.After(time.Now()) {
		return time.Until(t)
	}
	return 0
}
