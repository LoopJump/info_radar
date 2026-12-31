package collector

import (
	"context"
	"errors"
	"strings"

	"golang.org/x/net/html"
)

func articleText(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(x *html.Node) {
		if x.Type == html.ElementNode {
			switch strings.ToLower(x.Data) {
			case "script", "style", "noscript", "nav", "header", "footer", "aside", "form", "svg", "template":
				return
			}
		}
		if x.Type == html.TextNode {
			b.WriteString(x.Data)
			b.WriteByte(' ')
		}
		for c := x.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return strings.Join(strings.Fields(b.String()), " ")
}

// FetchArticle fetches an accessible public page and extracts a bounded text excerpt.
func (e *Engine) FetchArticle(ctx context.Context, address string) (string, string, error) {
	canonical, err := Canonical(address)
	if err != nil {
		return "", "", err
	}
	if err := PublicURL(canonical); err != nil {
		return "", "", err
	}
	data, _, _, err := e.fetchBytes(ctx, canonical, "", "", "text/html,application/xhtml+xml,text/plain;q=0.8", MaxBytes)
	if err != nil {
		return "", "", err
	}
	raw := strings.TrimSpace(string(data))
	if raw == "" {
		return "", "", errors.New("article_text_empty")
	}
	title, text := "", ""
	if strings.HasPrefix(strings.ToLower(raw), "<") {
		doc, err := parseHTML(data)
		if err != nil {
			return "", "", errors.New("article_text_unavailable")
		}
		if h1 := firstNode(doc, "h1", nil); h1 != nil {
			title = nodeText(h1)
		}
		if title == "" {
			if t := firstNode(doc, "title", nil); t != nil {
				title = nodeText(t)
			}
		}
		root := firstNode(doc, "article", nil)
		if root == nil {
			root = firstNode(doc, "main", nil)
		}
		if root == nil {
			root = firstNode(doc, "body", nil)
		}
		if root == nil {
			root = doc
		}
		text = articleText(root)
	} else {
		text = strings.Join(strings.Fields(raw), " ")
	}
	if text == "" {
		return "", "", errors.New("article_text_empty")
	}
	runes := []rune(text)
	if len(runes) > 20000 {
		text = string(runes[:20000])
	}
	if len([]rune(title)) > 300 {
		title = string([]rune(title)[:300])
	}
	return title, text, nil
}
