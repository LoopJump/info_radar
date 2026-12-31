package collector

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"sync"
	"time"
)

func hackerNewsListURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" {
		return "", errors.New("invalid_hackernews_url")
	}
	host := strings.ToLower(u.Hostname())
	if host == "news.ycombinator.com" {
		if strings.Contains(strings.ToLower(u.Path), "newest") {
			return "https://hacker-news.firebaseio.com/v0/newstories.json", nil
		}
		return "https://hacker-news.firebaseio.com/v0/topstories.json", nil
	}
	if host == "hacker-news.firebaseio.com" {
		if !strings.HasSuffix(u.Path, ".json") {
			return "", errors.New("invalid_hackernews_url")
		}
		return u.String(), nil
	}
	return "", errors.New("invalid_hackernews_url")
}

type hnItem struct {
	ID          int64  `json:"id"`
	Type        string `json:"type"`
	By          string `json:"by"`
	Time        int64  `json:"time"`
	Title       string `json:"title"`
	URL         string `json:"url"`
	Text        string `json:"text"`
	Deleted     bool   `json:"deleted"`
	Dead        bool   `json:"dead"`
	Score       int    `json:"score"`
	Descendants int    `json:"descendants"`
}

func (e *Engine) fetchHN(ctx context.Context, req Request) (Page, error) {
	listURL, err := hackerNewsListURL(req.URL)
	if err != nil {
		return Page{}, err
	}
	data, header, notModified, err := e.fetchBytes(ctx, listURL, req.ETag, req.Modified, "application/json", MaxPageBytes)
	if err != nil {
		return Page{}, err
	}
	if notModified {
		return Page{Items: []Item{}, ETag: req.ETag, Modified: req.Modified, NotModified: true, Done: true, Warnings: []string{"Hacker News 未变化"}}, nil
	}
	var ids []int64
	if json.Unmarshal(data, &ids) != nil {
		return Page{}, errors.New("invalid_hackernews_response")
	}
	limit := req.Limit
	if limit <= 0 || limit > 50 {
		limit = 30
	}
	if len(ids) > limit {
		ids = ids[:limit]
	}
	items := make([]Item, len(ids))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	var mu sync.Mutex
	var firstErr error
	for i, id := range ids {
		wg.Add(1)
		go func(i int, id int64) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			itemURL := "https://hacker-news.firebaseio.com/v0/item/" + jsonNumber(id) + ".json"
			raw, _, _, err := e.fetchBytes(ctx, itemURL, "", "", "application/json", 1024*1024)
			if err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
				return
			}
			var item hnItem
			if json.Unmarshal(raw, &item) != nil || item.ID == 0 || item.Deleted || item.Dead || item.Title == "" {
				return
			}
			discussion := "https://news.ycombinator.com/item?id=" + jsonNumber(item.ID)
			link := strings.TrimSpace(item.URL)
			if link == "" {
				link = discussion
			}
			canonical, err := Canonical(link)
			if err != nil {
				canonical = discussion
			}
			var published *time.Time
			if item.Time > 0 {
				t := time.Unix(item.Time, 0).UTC()
				published = &t
			}
			authors := []string{}
			if item.By != "" {
				authors = append(authors, item.By)
			}
			text := strings.TrimSpace(item.Title + " " + Text(item.Text))
			items[i] = Item{Key: "hn:" + jsonNumber(item.ID), URL: canonical, Title: strings.TrimSpace(item.Title), Published: published, Authors: authors, Text: text}
		}(i, id)
	}
	wg.Wait()
	if firstErr != nil && ctx.Err() != nil {
		return Page{}, ctx.Err()
	}
	out := []Item{}
	for _, item := range items {
		if item.Key != "" {
			out = append(out, item)
		}
	}
	if firstErr != nil && len(out) == 0 {
		return Page{}, firstErr
	}
	page := Page{Items: out, ETag: header.Get("ETag"), Modified: header.Get("Last-Modified"), Done: true, Warnings: []string{"Hacker News 热榜只代表当前榜单，不用于证明历史完整性"}, Fingerprint: pageFingerprint(out)}
	return page, nil
}
