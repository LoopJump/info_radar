package collector

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const MaxPageBytes = 8 * 1024 * 1024

type Request struct {
	Connector string
	URL       string
	Rules     json.RawMessage
	Config    json.RawMessage
	ETag      string
	Modified  string
	Cursor    string
	Since     *time.Time
	Until     *time.Time
	Limit     int
	GitHubKey string
}

type Connector interface {
	Name() string
	Fetch(context.Context, Request) (Page, error)
}

type Engine struct {
	Client          *http.Client
	RSS             *RSS
	GitHubTokenFile string
}

func NewEngine() *Engine {
	r := New()
	return &Engine{Client: r.Client, RSS: r}
}

func NewEngineWithClient(c *http.Client) *Engine {
	if c == nil {
		c = NewClient()
	}
	return &Engine{Client: c, RSS: &RSS{Client: c}}
}

func (e *Engine) client() *http.Client {
	if e != nil && e.Client != nil {
		return e.Client
	}
	if e != nil && e.RSS != nil && e.RSS.Client != nil {
		return e.RSS.Client
	}
	return NewClient()
}

func (e *Engine) Fetch(ctx context.Context, req Request) (Page, error) {
	if req.Connector == "" {
		req.Connector = "rss"
	}
	if req.Limit <= 0 {
		req.Limit = 100
	}
	switch req.Connector {
	case "rss":
		r := &RSS{Client: e.client()}
		return r.Fetch(ctx, req.URL, req.ETag, req.Modified)
	case "arxiv":
		r := &RSS{Client: e.client()}
		p, err := r.Fetch(ctx, req.URL, req.ETag, req.Modified)
		if err != nil {
			return p, err
		}
		p.Warnings = append([]string{"arXiv 仅覆盖当前查询窗口可返回的论文，版本变化会重新分析"}, p.Warnings...)
		return p, nil
	case "web":
		return e.fetchWeb(ctx, req)
	case "github":
		return e.fetchGitHub(ctx, req)
	case "hackernews":
		return e.fetchHN(ctx, req)
	case "academic":
		return e.fetchAcademic(ctx, req)
	default:
		return Page{}, errors.New("unsupported_connector")
	}
}

func (e *Engine) fetchBytes(ctx context.Context, address, etag, modified, accept string, maxBytes int64) ([]byte, http.Header, bool, error) {
	if err := PublicURL(address); err != nil {
		return nil, nil, false, err
	}
	req, err := http.NewRequestWithContext(ctx, "GET", address, nil)
	if err != nil {
		return nil, nil, false, errors.New("invalid_url")
	}
	req.Header.Set("User-Agent", "InfoRadar/0.2 reader")
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	if modified != "" {
		req.Header.Set("If-Modified-Since", modified)
	}
	resp, err := e.client().Do(req)
	if err != nil {
		return nil, nil, false, errors.New("source_fetch_failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode == 304 {
		return nil, resp.Header, true, nil
	}
	if resp.StatusCode != 200 {
		delay := retryAfterSeconds(resp.Header.Get("Retry-After"))
		return nil, resp.Header, false, &HTTPError{Status: resp.StatusCode, After: delay}
	}
	if maxBytes <= 0 {
		maxBytes = MaxPageBytes
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil || int64(len(data)) > maxBytes {
		return nil, resp.Header, false, errors.New("source_size_limit")
	}
	return data, resp.Header, false, nil
}

func retryAfterSeconds(raw string) time.Duration {
	if n, e := strconv.Atoi(raw); e == nil && n > 0 {
		return time.Duration(n) * time.Second
	}
	if t, e := http.ParseTime(raw); e == nil && t.After(time.Now()) {
		return time.Until(t)
	}
	return 0
}

func parseDate(raw string) *time.Time {
	if t := date(raw); t != nil {
		return t
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05Z0700", "2006-01-02 15:04:05", "Jan 2, 2006", "January 2, 2006"} {
		if t, err := time.Parse(layout, strings.TrimSpace(raw)); err == nil {
			return &t
		}
	}
	return nil
}

func hashBytes(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func Fingerprint(title, text string) string {
	return contentFingerprint(title, text)
}

func contentFingerprint(title, text string) string {
	normalized := strings.ToLower(strings.Join(strings.Fields(Text(title+" "+text)), " "))
	if normalized == "" {
		return ""
	}
	h := sha256.Sum256([]byte(normalized))
	return hex.EncodeToString(h[:])
}

func pageFingerprint(items []Item) string {
	keys := make([]string, len(items))
	for i, item := range items {
		keys[i] = item.Key + "|" + item.URL + "|" + item.Title
	}
	return hashBytes([]byte(strings.Join(keys, "\n")))
}

func pageDone(p *Page) {
	if p.Done || p.NextCursor == "" {
		p.Done = true
	}
}

func httpStatusError(status int, header http.Header) error {
	return &HTTPError{Status: status, After: retryAfterSeconds(header.Get("Retry-After"))}
}

func wrapErr(code string, err error) error {
	if err == nil {
		return nil
	}
	if err.Error() == code {
		return err
	}
	return fmt.Errorf("%s: %w", code, err)
}
