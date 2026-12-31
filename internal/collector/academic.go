package collector

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"
)

func academicAPIURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" {
		return "", errors.New("invalid_academic_url")
	}
	host := strings.ToLower(u.Hostname())
	if host != "dblp.org" && host != "dblp.uni-trier.de" {
		return "", errors.New("invalid_academic_url")
	}
	if u.Path == "/search/publ/api" {
		q := u.Query()
		if q.Get("format") == "" {
			q.Set("format", "json")
		}
		if q.Get("h") == "" {
			q.Set("h", "100")
		}
		u.RawQuery = q.Encode()
		return u.String(), nil
	}
	path := strings.Trim(u.Path, "/")
	if strings.HasPrefix(path, "db/") {
		venue := strings.TrimPrefix(path, "db/")
		venue = strings.TrimSuffix(venue, "/index.html")
		venue = strings.Trim(venue, "/")
		if venue == "" {
			return "", errors.New("invalid_academic_url")
		}
		values := url.Values{}
		values.Set("q", "streamid:"+venue+":")
		values.Set("format", "json")
		values.Set("h", "100")
		return "https://dblp.org/search/publ/api?" + values.Encode(), nil
	}
	return "", errors.New("invalid_academic_url")
}

func (e *Engine) fetchAcademic(ctx context.Context, req Request) (Page, error) {
	apiURL, err := academicAPIURL(req.URL)
	if err != nil {
		return Page{}, err
	}
	data, header, notModified, err := e.fetchBytes(ctx, apiURL, req.ETag, req.Modified, "application/json", MaxPageBytes)
	if err != nil {
		return Page{}, err
	}
	if notModified {
		return Page{Items: []Item{}, ETag: req.ETag, Modified: req.Modified, NotModified: true, Done: true, Warnings: []string{"学术来源未变化"}}, nil
	}
	var doc struct {
		Result struct {
			Hits struct {
				Total string `json:"@total"`
				Hit   []struct {
					Info struct {
						Title   string          `json:"title"`
						Year    string          `json:"year"`
						Venue   string          `json:"venue"`
						Key     string          `json:"key"`
						URL     string          `json:"url"`
						EE      json.RawMessage `json:"ee"`
						DOI     string          `json:"doi"`
						Authors json.RawMessage `json:"authors"`
					} `json:"info"`
				} `json:"hit"`
			} `json:"hits"`
		} `json:"result"`
	}
	if json.Unmarshal(data, &doc) != nil {
		return Page{}, errors.New("invalid_academic_response")
	}
	page := Page{Items: []Item{}, ETag: header.Get("ETag"), Modified: header.Get("Last-Modified"), Done: true, Warnings: []string{"DBLP/学术目录仅覆盖索引记录，缺少摘要时仅保留书目信息"}}
	for _, hit := range doc.Result.Hits.Hit {
		info := hit.Info
		title := strings.TrimSpace(Text(info.Title))
		if title == "" {
			continue
		}
		link := ""
		if info.DOI != "" {
			link = "https://doi.org/" + strings.TrimPrefix(info.DOI, "https://doi.org/")
		}
		if link == "" {
			link = firstString(info.EE)
		}
		if link == "" {
			link = info.URL
		}
		if link == "" {
			continue
		}
		canonical, err := Canonical(link)
		if err != nil {
			continue
		}
		authors := parseDBLPAuthors(info.Authors)
		var published *time.Time
		if len(info.Year) == 4 {
			if year, err := time.Parse("2006", info.Year); err == nil {
				t := time.Date(year.Year(), 1, 1, 0, 0, 0, 0, time.UTC)
				published = &t
			}
		}
		key := info.Key
		if key == "" {
			key = canonical
		}
		text := title
		if info.Venue != "" || info.Year != "" {
			text = strings.TrimSpace(title + " " + info.Venue + " " + info.Year)
		}
		page.Items = append(page.Items, Item{Key: "academic:" + key, URL: canonical, Title: title, Published: published, Authors: authors, Text: text})
	}
	page.Fingerprint = pageFingerprint(page.Items)
	return page, nil
}

func firstString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var list []string
	if json.Unmarshal(raw, &list) == nil && len(list) > 0 {
		return list[0]
	}
	return ""
}

func parseDBLPAuthors(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return []string{}
	}
	type person struct {
		Text string `json:"text"`
	}
	var single person
	if json.Unmarshal(raw, &single) == nil && single.Text != "" {
		return []string{single.Text}
	}
	var wrapper struct {
		Author json.RawMessage `json:"author"`
	}
	if json.Unmarshal(raw, &wrapper) == nil && len(wrapper.Author) > 0 {
		var one person
		if json.Unmarshal(wrapper.Author, &one) == nil && one.Text != "" {
			return []string{one.Text}
		}
		var many []person
		if json.Unmarshal(wrapper.Author, &many) == nil {
			out := make([]string, 0, len(many))
			for _, p := range many {
				if p.Text != "" {
					out = append(out, p.Text)
				}
			}
			return out
		}
	}
	var many []person
	if json.Unmarshal(raw, &many) == nil {
		out := make([]string, 0, len(many))
		for _, p := range many {
			if p.Text != "" {
				out = append(out, p.Text)
			}
		}
		return out
	}
	return []string{}
}
