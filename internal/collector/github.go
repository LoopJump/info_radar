package collector

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

func githubAPIURL(raw string) (string, string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" {
		return "", "", errors.New("invalid_github_url")
	}
	host := strings.ToLower(u.Hostname())
	path := strings.Trim(strings.TrimSuffix(u.Path, "/"), "/")
	parts := strings.Split(path, "/")
	mode := "releases"
	if host == "github.com" {
		if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
			return "", "", errors.New("invalid_github_url")
		}
		owner, repo := parts[0], strings.TrimSuffix(parts[1], ".git")
		if len(parts) >= 3 {
			switch parts[2] {
			case "releases", "tags":
				mode = "releases"
			case "commits":
				mode = "commits"
			default:
				return "", "", errors.New("unsupported_github_scope")
			}
		}
		if mode == "commits" {
			return "https://api.github.com/repos/" + owner + "/" + repo + "/commits?per_page=50", mode, nil
		}
		return "https://api.github.com/repos/" + owner + "/" + repo + "/releases?per_page=50", mode, nil
	}
	if host == "api.github.com" {
		if len(parts) < 4 || parts[0] != "repos" {
			return "", "", errors.New("invalid_github_url")
		}
		if len(parts) >= 5 && parts[4] == "commits" {
			mode = "commits"
		} else if len(parts) >= 5 && (parts[4] == "releases" || parts[4] == "tags") {
			mode = "releases"
		}
		return u.String(), mode, nil
	}
	return "", "", errors.New("invalid_github_url")
}

func (e *Engine) fetchGitHub(ctx context.Context, req Request) (Page, error) {
	apiURL, mode, err := githubAPIURL(req.URL)
	if err != nil {
		return Page{}, err
	}
	if err := PublicURL(apiURL); err != nil {
		return Page{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, "GET", apiURL, nil)
	if err != nil {
		return Page{}, errors.New("invalid_url")
	}
	httpReq.Header.Set("User-Agent", "InfoRadar/0.2")
	httpReq.Header.Set("Accept", "application/vnd.github+json")
	if req.ETag != "" {
		httpReq.Header.Set("If-None-Match", req.ETag)
	}
	if req.Modified != "" {
		httpReq.Header.Set("If-Modified-Since", req.Modified)
	}
	if tokenFile := e.GitHubTokenFile; tokenFile != "" {
		if b, err := os.ReadFile(tokenFile); err == nil {
			if token := strings.TrimSpace(string(b)); token != "" {
				httpReq.Header.Set("Authorization", "Bearer "+token)
			}
		}
	}
	resp, err := e.client().Do(httpReq)
	if err != nil {
		return Page{}, errors.New("source_fetch_failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode == 304 {
		return Page{Items: []Item{}, ETag: req.ETag, Modified: req.Modified, NotModified: true, Done: true, Warnings: []string{"GitHub 未变化"}}, nil
	}
	if resp.StatusCode != 200 {
		return Page{}, httpStatusError(resp.StatusCode, resp.Header)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxPageBytes+1))
	if err != nil || len(data) > MaxPageBytes {
		return Page{}, errors.New("source_size_limit")
	}
	page := Page{Items: []Item{}, ETag: resp.Header.Get("ETag"), Modified: resp.Header.Get("Last-Modified"), Done: true}
	if mode == "commits" {
		var commits []struct {
			SHA    string `json:"sha"`
			HTML   string `json:"html_url"`
			Commit struct {
				Message string `json:"message"`
				Author  struct {
					Name string    `json:"name"`
					Date time.Time `json:"date"`
				} `json:"author"`
			} `json:"commit"`
			Author struct {
				Login string `json:"login"`
			} `json:"author"`
		}
		if json.Unmarshal(data, &commits) != nil {
			return Page{}, errors.New("invalid_github_response")
		}
		page.Warnings = []string{"GitHub 提交记录仅覆盖默认分支最近 50 条"}
		for _, c := range commits {
			if c.SHA == "" || c.HTML == "" {
				continue
			}
			title := strings.TrimSpace(strings.SplitN(c.Commit.Message, "\n", 2)[0])
			if title == "" {
				title = c.SHA[:minInt(7, len(c.SHA))]
			}
			authors := []string{}
			if c.Author.Login != "" {
				authors = append(authors, c.Author.Login)
			} else if c.Commit.Author.Name != "" {
				authors = append(authors, c.Commit.Author.Name)
			}
			var published *time.Time
			if !c.Commit.Author.Date.IsZero() {
				t := c.Commit.Author.Date
				published = &t
			}
			page.Items = append(page.Items, Item{Key: "commit:" + c.SHA, URL: c.HTML, Title: title, Published: published, Authors: authors, Text: c.Commit.Message})
		}
	} else {
		var releases []struct {
			ID          int64     `json:"id"`
			TagName     string    `json:"tag_name"`
			Name        string    `json:"name"`
			HTMLURL     string    `json:"html_url"`
			Body        string    `json:"body"`
			Draft       bool      `json:"draft"`
			Prerelease  bool      `json:"prerelease"`
			PublishedAt time.Time `json:"published_at"`
			CreatedAt   time.Time `json:"created_at"`
			Author      struct {
				Login string `json:"login"`
			} `json:"author"`
		}
		if json.Unmarshal(data, &releases) != nil {
			return Page{}, errors.New("invalid_github_response")
		}
		page.Warnings = []string{"GitHub Releases 仅覆盖公开仓库最近发布，不包含仓库全部历史"}
		for _, r := range releases {
			if r.Draft || r.HTMLURL == "" {
				continue
			}
			title := strings.TrimSpace(r.Name)
			if title == "" {
				title = r.TagName
			}
			if title == "" {
				title = "GitHub Release"
			}
			var published *time.Time
			t := r.PublishedAt
			if t.IsZero() {
				t = r.CreatedAt
			}
			if !t.IsZero() {
				published = &t
			}
			authors := []string{}
			if r.Author.Login != "" {
				authors = append(authors, r.Author.Login)
			}
			key := "release:" + r.TagName
			if r.ID != 0 {
				key = "release:" + jsonNumber(r.ID)
			}
			page.Items = append(page.Items, Item{Key: key, URL: r.HTMLURL, Title: title, Published: published, Authors: authors, Text: r.Body})
		}
	}
	if len(page.Items) > 1000 {
		return Page{}, errors.New("source_item_limit")
	}
	page.Fingerprint = pageFingerprint(page.Items)
	return page, nil
}

func jsonNumber(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
