package collector

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const MaxBytes = 5 * 1024 * 1024

var tag = regexp.MustCompile(`<[^>]*>`)

func Text(s string) string {
	return strings.Join(strings.Fields(html.UnescapeString(tag.ReplaceAllString(s, " "))), " ")
}
func Canonical(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return "", errors.New("invalid_public_url")
	}
	u.Fragment = ""
	u.Host = strings.ToLower(u.Host)
	q := u.Query()
	for k := range q {
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, "utm_") || trackingParams[lk] {
			q.Del(k)
		}
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

var trackingParams = map[string]bool{"fbclid": true, "gclid": true, "dclid": true, "msclkid": true, "yclid": true, "mc_cid": true, "mc_eid": true, "igshid": true, "spm": true, "ref": true, "ref_src": true, "source": true, "_hsenc": true, "_hsmi": true, "mkt_tok": true, "si": true}

var denied = []string{"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.0.0.0/24", "192.0.2.0/24", "192.168.0.0/16", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4", "::/96", "::1/128", "64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/23", "2002::/16", "fc00::/7", "fe80::/10", "ff00::/8"}

func Public(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsGlobalUnicast() || a.IsPrivate() {
		return false
	}
	for _, s := range denied {
		if netip.MustParsePrefix(s).Contains(a) {
			return false
		}
	}
	return true
}
func PublicURL(raw string) error {
	canonical, err := Canonical(raw)
	if err != nil {
		return err
	}
	u, _ := url.Parse(canonical)
	if a, err := netip.ParseAddr(u.Hostname()); err == nil && !Public(a) {
		return errors.New("blocked_private_address")
	}
	if strings.EqualFold(u.Hostname(), "localhost") || strings.HasSuffix(u.Hostname(), ".localhost") {
		return errors.New("blocked_private_address")
	}
	return nil
}
func NewClient() *http.Client {
	tr := &http.Transport{Proxy: nil, ResponseHeaderTimeout: 10 * time.Second, TLSHandshakeTimeout: 10 * time.Second, MaxIdleConns: 20, MaxConnsPerHost: 2, IdleConnTimeout: 30 * time.Second}
	tr.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, errors.New("invalid_target")
		}
		ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return nil, errors.New("dns_failed")
		}
		if len(ips) == 0 {
			return nil, errors.New("dns_empty")
		}
		for _, ip := range ips {
			if !Public(ip) {
				return nil, errors.New("blocked_private_address")
			}
		}
		var last error
		for _, ip := range ips {
			c, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if err == nil {
				return c, nil
			}
			last = err
		}
		_ = last
		return nil, errors.New("connect_failed")
	}
	return &http.Client{Transport: tr, Timeout: 15 * time.Second, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > 3 {
			return errors.New("redirect_limit")
		}
		return PublicURL(r.URL.String())
	}}
}

type Item struct {
	Key         string     `json:"external_key"`
	URL         string     `json:"url"`
	Title       string     `json:"title"`
	Published   *time.Time `json:"published_at"`
	Updated     *time.Time `json:"updated_at,omitempty"`
	Authors     []string   `json:"authors"`
	Language    string     `json:"language,omitempty"`
	Text        string     `json:"-"`
	Fingerprint string     `json:"-"`
}
type Page struct {
	Items         []Item          `json:"items"`
	ETag          string          `json:"etag"`
	Modified      string          `json:"modified"`
	NotModified   bool            `json:"not_modified"`
	Warnings      []string        `json:"warnings"`
	NextCursor    string          `json:"next_cursor,omitempty"`
	Done          bool            `json:"done"`
	CoverageStart *time.Time      `json:"coverage_start,omitempty"`
	CoverageEnd   *time.Time      `json:"coverage_end,omitempty"`
	Fingerprint   string          `json:"fingerprint,omitempty"`
	Rules         json.RawMessage `json:"rules,omitempty"`
}
type HTTPError struct {
	Status int
	After  time.Duration
}

func (e *HTTPError) Error() string             { return fmt.Sprintf("source_http_%d", e.Status) }
func (e *HTTPError) Retryable() bool           { return e.Status == 429 || e.Status == 408 || e.Status >= 500 }
func (e *HTTPError) RetryAfter() time.Duration { return e.After }

type RSS struct{ Client *http.Client }

func New() *RSS { return &RSS{Client: NewClient()} }
func (r *RSS) Fetch(ctx context.Context, address, etag, modified string) (Page, error) {
	p := Page{Items: []Item{}, Warnings: []string{"RSS 仅覆盖来源当前提供的条目，不保证完整历史"}}
	if err := PublicURL(address); err != nil {
		return p, err
	}
	req, err := http.NewRequestWithContext(ctx, "GET", address, nil)
	if err != nil {
		return p, errors.New("invalid_url")
	}
	req.Header.Set("User-Agent", "InfoRadar/0.1 RSS reader")
	req.Header.Set("If-None-Match", etag)
	req.Header.Set("If-Modified-Since", modified)
	resp, err := r.Client.Do(req)
	if err != nil {
		return p, errors.New("source_fetch_failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode == 304 {
		p.NotModified = true
		return p, nil
	}
	if resp.StatusCode != 200 {
		delay := time.Duration(0)
		raw := resp.Header.Get("Retry-After")
		if n, e := strconv.Atoi(raw); e == nil && n > 0 {
			delay = time.Duration(n) * time.Second
		} else if t, e := http.ParseTime(raw); e == nil && t.After(time.Now()) {
			delay = time.Until(t)
		}
		return p, &HTTPError{resp.StatusCode, delay}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxBytes+1))
	if err != nil || len(data) > MaxBytes {
		return p, errors.New("source_size_limit")
	}
	base := address
	if resp.Request != nil && resp.Request.URL != nil {
		base = resp.Request.URL.String()
	}
	p, err = Parse(data, base)
	p.ETag = resp.Header.Get("ETag")
	p.Modified = resp.Header.Get("Last-Modified")
	return p, err
}
func date(s string) *time.Time {
	for _, layout := range []string{time.RFC3339Nano, time.RFC1123Z, time.RFC1123, time.RFC822Z, time.RFC822, "Mon, 2 Jan 2006 15:04:05 -0700", "2006-01-02"} {
		if t, e := time.Parse(layout, strings.TrimSpace(s)); e == nil {
			return &t
		}
	}
	return nil
}
func Parse(data []byte, base string) (Page, error) {
	p := Page{Items: []Item{}, Warnings: []string{"仅覆盖 RSS/Atom 当前条目"}}
	var doc struct {
		XMLName xml.Name
		Channel struct {
			Items []struct{ GUID, Link, Title, Description, Encoded, PubDate, Author, Creator string } `xml:"item"`
		} `xml:"channel"`
		Entries []struct {
			ID        string `xml:"id"`
			Title     string `xml:"title"`
			Summary   string `xml:"summary"`
			Content   string `xml:"content"`
			Published string `xml:"published"`
			Updated   string `xml:"updated"`
			Links     []struct {
				Href string `xml:"href,attr"`
				Rel  string `xml:"rel,attr"`
			} `xml:"link"`
			Authors []struct {
				Name string `xml:"name"`
			} `xml:"author"`
		} `xml:"entry"`
	}
	// RSS uses lower-case element names; a separate wire struct keeps namespaces optional.
	var rss struct {
		Channel struct {
			Items []struct {
				GUID        string `xml:"guid"`
				Link        string `xml:"link"`
				Title       string `xml:"title"`
				Description string `xml:"description"`
				Encoded     string `xml:"encoded"`
				PubDate     string `xml:"pubDate"`
				Author      string `xml:"author"`
				Creator     string `xml:"creator"`
			} `xml:"item"`
		} `xml:"channel"`
	}
	if xml.Unmarshal(data, &doc) != nil {
		return p, errors.New("invalid_feed_xml")
	}
	root, _ := url.Parse(base)
	appendItem := func(key, link, title, text, published string, authors []string) {
		u, e := url.Parse(strings.TrimSpace(link))
		if e != nil {
			return
		}
		u = root.ResolveReference(u)
		canonical, e := Canonical(u.String())
		if e != nil || strings.TrimSpace(title) == "" {
			p.Warnings = append(p.Warnings, "条目缺少标题或有效链接")
			return
		}
		if key == "" {
			key = canonical
		}
		p.Items = append(p.Items, Item{Key: key, URL: canonical, Title: Text(title), Published: date(published), Authors: authors, Text: Text(text)})
	}
	switch doc.XMLName.Local {
	case "rss":
		if xml.Unmarshal(data, &rss) != nil {
			return p, errors.New("invalid_rss")
		}
		for _, i := range rss.Channel.Items {
			text := i.Encoded
			if text == "" {
				text = i.Description
			}
			authors := []string{}
			if i.Creator != "" {
				authors = append(authors, i.Creator)
			} else if i.Author != "" {
				authors = append(authors, i.Author)
			}
			appendItem(i.GUID, i.Link, i.Title, text, i.PubDate, authors)
		}
	case "feed":
		for _, i := range doc.Entries {
			link := ""
			for _, l := range i.Links {
				if l.Rel == "alternate" || l.Rel == "" {
					link = l.Href
					break
				}
			}
			text := i.Content
			if text == "" {
				text = i.Summary
			}
			published := i.Published
			if published == "" {
				published = i.Updated
			}
			authors := []string{}
			for _, a := range i.Authors {
				authors = append(authors, a.Name)
			}
			appendItem(i.ID, link, i.Title, text, published, authors)
		}
	default:
		return p, errors.New("unsupported_feed_format")
	}
	if len(p.Items) > 1000 {
		return p, errors.New("source_item_limit")
	}
	p.Done = true
	return p, nil
}
