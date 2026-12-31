package collector

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"golang.org/x/net/html"
)

type WebRules struct {
	Item     string `json:"item"`
	Title    string `json:"title"`
	Link     string `json:"link"`
	Time     string `json:"time,omitempty"`
	Summary  string `json:"summary,omitempty"`
	Next     string `json:"next,omitempty"`
	MaxPages int    `json:"max_pages,omitempty"`
}

func (r WebRules) normalized() WebRules {
	if r.MaxPages == 0 {
		r.MaxPages = 5
	}
	return r
}

func ValidateWebRules(raw json.RawMessage) (WebRules, error) {
	var r WebRules
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return r, errors.New("invalid_web_rules")
	}
	r = r.normalized()
	if r.MaxPages < 1 || r.MaxPages > 20 {
		return r, errors.New("invalid_web_rules")
	}
	for _, s := range []string{r.Item, r.Title, r.Link, r.Time, r.Summary, r.Next} {
		if s == "" {
			continue
		}
		if _, err := parseSelector(s); err != nil {
			return r, errors.New("invalid_web_rules")
		}
	}
	if r.Item == "" || r.Title == "" || r.Link == "" {
		return r, errors.New("invalid_web_rules")
	}
	return r, nil
}

type selPart struct {
	tag     string
	id      string
	classes []string
	attrs   map[string]string
	hasAttr []string
}

func parseSelector(selector string) ([]selPart, error) {
	fields := strings.Fields(strings.TrimSpace(selector))
	if len(fields) == 0 || len(fields) > 6 {
		return nil, errors.New("invalid_selector")
	}
	parts := make([]selPart, 0, len(fields))
	for _, field := range fields {
		part, err := parseSelPart(field)
		if err != nil {
			return nil, err
		}
		parts = append(parts, part)
	}
	return parts, nil
}

func parseSelPart(s string) (selPart, error) {
	var p selPart
	p.attrs = map[string]string{}
	if s == "" || len(s) > 120 {
		return p, errors.New("invalid_selector")
	}
	for _, bad := range []string{">", "+", "~", ":", "*", "\\", "(", ")", "="} {
		if strings.Contains(s, bad) && !(bad == "=" && strings.Contains(s, "[")) {
			return p, errors.New("invalid_selector")
		}
	}
	i := 0
	for i < len(s) && isIdent(s[i]) {
		i++
	}
	if i > 0 {
		p.tag = strings.ToLower(s[:i])
	}
	for i < len(s) {
		switch s[i] {
		case '.', '#':
			kind := s[i]
			i++
			start := i
			for i < len(s) && isIdent(s[i]) {
				i++
			}
			if i == start {
				return p, errors.New("invalid_selector")
			}
			if kind == '.' {
				p.classes = append(p.classes, s[start:i])
			} else {
				if p.id != "" {
					return p, errors.New("invalid_selector")
				}
				p.id = s[start:i]
			}
		case '[':
			end := strings.IndexByte(s[i:], ']')
			if end < 0 {
				return p, errors.New("invalid_selector")
			}
			body := strings.TrimSpace(s[i+1 : i+end])
			if body == "" {
				return p, errors.New("invalid_selector")
			}
			if eq := strings.IndexByte(body, '='); eq >= 0 {
				name := strings.TrimSpace(body[:eq])
				val := strings.TrimSpace(body[eq+1:])
				if name == "" || val == "" || strings.ContainsAny(name, " \t'\"<>") || strings.ContainsAny(val, " \t'\"<>") {
					return p, errors.New("invalid_selector")
				}
				p.attrs[strings.ToLower(name)] = strings.Trim(val, `"'`)
			} else {
				if strings.ContainsAny(body, " \t'\"<>") {
					return p, errors.New("invalid_selector")
				}
				p.hasAttr = append(p.hasAttr, strings.ToLower(body))
			}
			i += end + 1
		default:
			return p, errors.New("invalid_selector")
		}
	}
	if p.tag == "" && p.id == "" && len(p.classes) == 0 && len(p.attrs) == 0 && len(p.hasAttr) == 0 {
		return p, errors.New("invalid_selector")
	}
	return p, nil
}

func isIdent(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '-' || b == '_'
}

func attr(n *html.Node, name string) string {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, name) {
			return a.Val
		}
	}
	return ""
}

func hasClass(n *html.Node, class string) bool {
	for _, c := range strings.Fields(attr(n, "class")) {
		if c == class {
			return true
		}
	}
	return false
}

func matchPart(n *html.Node, p selPart) bool {
	if n == nil || n.Type != html.ElementNode {
		return false
	}
	if p.tag != "" && strings.ToLower(n.Data) != p.tag {
		return false
	}
	if p.id != "" && attr(n, "id") != p.id {
		return false
	}
	for _, c := range p.classes {
		if !hasClass(n, c) {
			return false
		}
	}
	for _, a := range p.hasAttr {
		if attr(n, a) == "" {
			return false
		}
	}
	for k, v := range p.attrs {
		if attr(n, k) != v {
			return false
		}
	}
	return true
}

func matchSelector(n *html.Node, parts []selPart, stop *html.Node) bool {
	if len(parts) == 0 || !matchPart(n, parts[len(parts)-1]) {
		return false
	}
	if len(parts) == 1 {
		return true
	}
	for p := n.Parent; p != nil && p != stop; p = p.Parent {
		if matchSelector(p, parts[:len(parts)-1], stop) {
			return true
		}
	}
	return false
}

func findNodes(root *html.Node, selector string, within *html.Node) []*html.Node {
	parts, err := parseSelector(selector)
	if err != nil {
		return nil
	}
	out := []*html.Node{}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && matchSelector(n, parts, within) {
			out = append(out, n)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	if root != nil {
		walk(root)
	}
	return out
}

func firstNode(root *html.Node, selector string, within *html.Node) *html.Node {
	nodes := findNodes(root, selector, within)
	if len(nodes) == 0 {
		return nil
	}
	return nodes[0]
}

func nodeText(n *html.Node) string {
	if n == nil {
		return ""
	}
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(x *html.Node) {
		if x.Type == html.ElementNode && (strings.EqualFold(x.Data, "script") || strings.EqualFold(x.Data, "style") || strings.EqualFold(x.Data, "noscript")) {
			return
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

func extractHref(n *html.Node) string {
	if n == nil {
		return ""
	}
	if h := strings.TrimSpace(attr(n, "href")); h != "" {
		return h
	}
	var found string
	var walk func(*html.Node)
	walk = func(x *html.Node) {
		if found != "" {
			return
		}
		if x.Type == html.ElementNode && strings.EqualFold(x.Data, "a") {
			if h := strings.TrimSpace(attr(x, "href")); h != "" {
				found = h
				return
			}
		}
		for c := x.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return found
}

func extractTime(n *html.Node) *time.Time {
	if n == nil {
		return nil
	}
	if v := strings.TrimSpace(attr(n, "datetime")); v != "" {
		if t := parseDate(v); t != nil {
			return t
		}
	}
	if v := strings.TrimSpace(attr(n, "content")); v != "" {
		if t := parseDate(v); t != nil {
			return t
		}
	}
	return parseDate(nodeText(n))
}

func extractWebItems(doc *html.Node, base string, rules WebRules) ([]Item, []string) {
	rules = rules.normalized()
	baseURL, _ := url.Parse(base)
	itemNodes := findNodes(doc, rules.Item, nil)
	items := []Item{}
	warnings := []string{}
	seen := map[string]bool{}
	for _, itemNode := range itemNodes {
		linkNode := firstNode(itemNode, rules.Link, itemNode)
		titleNode := firstNode(itemNode, rules.Title, itemNode)
		title := nodeText(titleNode)
		href := extractHref(linkNode)
		if href == "" {
			warnings = append(warnings, "条目缺少链接")
			continue
		}
		u, err := url.Parse(strings.TrimSpace(href))
		if err != nil {
			continue
		}
		if baseURL != nil {
			u = baseURL.ResolveReference(u)
		}
		canonical, err := Canonical(u.String())
		if err != nil || title == "" {
			warnings = append(warnings, "条目缺少标题或有效链接")
			continue
		}
		if seen[canonical] {
			continue
		}
		seen[canonical] = true
		var published *time.Time
		if rules.Time != "" {
			published = extractTime(firstNode(itemNode, rules.Time, itemNode))
		}
		summary := ""
		if rules.Summary != "" {
			summary = nodeText(firstNode(itemNode, rules.Summary, itemNode))
		}
		if summary == "" {
			summary = nodeText(itemNode)
		}
		items = append(items, Item{Key: canonical, URL: canonical, Title: title, Published: published, Authors: []string{}, Text: summary})
	}
	return items, warnings
}

func parseHTML(data []byte) (*html.Node, error) {
	doc, err := html.Parse(bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("invalid_html")
	}
	return doc, nil
}

func (e *Engine) fetchWeb(ctx context.Context, req Request) (Page, error) {
	rules := WebRules{}
	suggested := false
	if len(bytes.TrimSpace(req.Rules)) > 0 && string(bytes.TrimSpace(req.Rules)) != "null" {
		var err error
		rules, err = ValidateWebRules(req.Rules)
		if err != nil {
			return Page{}, err
		}
	}
	address := req.URL
	if err := PublicURL(address); err != nil {
		return Page{}, err
	}
	base, _ := url.Parse(address)
	seenPages := map[string]bool{}
	allItems := []Item{}
	warnings := []string{"静态网页仅覆盖规则匹配到的当前页面及翻页内容"}
	var etag, modified string
	var firstHeader bool
	for pageNo := 0; pageNo < 20; pageNo++ {
		if pageNo > 0 {
			if rules.Next == "" || pageNo >= rules.normalized().MaxPages {
				break
			}
		}
		addressCanonical, err := Canonical(address)
		if err != nil {
			return Page{}, err
		}
		if seenPages[addressCanonical] {
			break
		}
		seenPages[addressCanonical] = true
		data, header, notModified, err := e.fetchBytes(ctx, addressCanonical, req.ETag, req.Modified, "text/html,application/xhtml+xml", MaxPageBytes)
		if err != nil {
			return Page{}, err
		}
		if notModified && pageNo == 0 {
			return Page{Items: []Item{}, ETag: req.ETag, Modified: req.Modified, NotModified: true, Done: true, Warnings: warnings}, nil
		}
		doc, err := parseHTML(data)
		if err != nil {
			return Page{}, err
		}
		if pageNo == 0 {
			etag = header.Get("ETag")
			modified = header.Get("Last-Modified")
			firstHeader = true
			if len(bytes.TrimSpace(req.Rules)) == 0 || string(bytes.TrimSpace(req.Rules)) == "null" {
				rules, _ = SuggestRules(data, addressCanonical)
				suggested = true
				if rules.Item == "" {
					return Page{Items: []Item{}, Warnings: append(warnings, "未能自动识别条目结构，请配置声明式规则")}, errors.New("web_rules_unmatched")
				}
			}
		}
		items, itemWarnings := extractWebItems(doc, addressCanonical, rules)
		allItems = append(allItems, items...)
		warnings = append(warnings, itemWarnings...)
		if len(allItems) > 1000 {
			return Page{}, errors.New("source_item_limit")
		}
		if rules.Next == "" {
			break
		}
		nextNode := firstNode(doc, rules.Next, nil)
		nextHref := extractHref(nextNode)
		if nextHref == "" {
			break
		}
		nextURL, err := url.Parse(strings.TrimSpace(nextHref))
		if err != nil {
			break
		}
		base, _ = url.Parse(addressCanonical)
		nextURL = base.ResolveReference(nextURL)
		if base != nil && !strings.EqualFold(nextURL.Hostname(), base.Hostname()) {
			warnings = append(warnings, "翻页链接跨域，已停止")
			break
		}
		address = nextURL.String()
	}
	_ = firstHeader
	p := Page{Items: allItems, ETag: etag, Modified: modified, Warnings: warnings, Done: true, Fingerprint: pageFingerprint(allItems)}
	if suggested {
		b, _ := json.Marshal(rules.normalized())
		p.Rules = b
		p.Warnings = append(p.Warnings, "已自动建议规则，请确认后使用")
	}
	return p, nil
}

type ruleScore struct {
	rules         WebRules
	items         []Item
	titleRate     float64
	linkUnique    float64
	score         float64
	missingFields []string
}

func scoreRule(doc *html.Node, base string, rules WebRules) ruleScore {
	rules = rules.normalized()
	items, _ := extractWebItems(doc, base, rules)
	rs := ruleScore{rules: rules, items: items}
	if len(items) == 0 {
		return rs
	}
	titleOK := 0
	links := map[string]bool{}
	for _, item := range items {
		if strings.TrimSpace(item.Title) != "" {
			titleOK++
		}
		if item.URL != "" {
			links[item.URL] = true
		}
	}
	rs.titleRate = float64(titleOK) / float64(len(items))
	rs.linkUnique = float64(len(links)) / float64(len(items))
	rs.score = float64(len(items))*2 + rs.titleRate*20 + rs.linkUnique*20
	if rules.Time != "" {
		withTime := 0
		for _, item := range items {
			if item.Published != nil {
				withTime++
			}
		}
		if withTime > 0 {
			rs.score += 5
		}
	}
	return rs
}

// SuggestRules inspects repeated page structure and proposes conservative declarative rules.
func SuggestRules(data []byte, base string) (WebRules, error) {
	doc, err := parseHTML(data)
	if err != nil {
		return WebRules{}, err
	}
	type selectorCount struct {
		selector string
		count    int
	}
	counts := map[string]int{}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			if sel := nodeSelector(n); sel != "" {
				counts[sel]++
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	candidatesSelectors := []selectorCount{}
	for sel, count := range counts {
		if count >= 3 {
			candidatesSelectors = append(candidatesSelectors, selectorCount{sel, count})
		}
	}
	if len(candidatesSelectors) == 0 {
		return WebRules{}, errors.New("web_rules_unmatched")
	}
	sort.SliceStable(candidatesSelectors, func(i, j int) bool {
		if candidatesSelectors[i].count == candidatesSelectors[j].count {
			return len(candidatesSelectors[i].selector) < len(candidatesSelectors[j].selector)
		}
		return candidatesSelectors[i].count > candidatesSelectors[j].count
	})
	if len(candidatesSelectors) > 8 {
		candidatesSelectors = candidatesSelectors[:8]
	}
	best := ruleScore{}
	found := false
	for _, candidate := range candidatesSelectors {
		for _, linkSel := range []string{"h2 a", "h3 a", "a", ".title a", "h2", "h3"} {
			for _, titleSel := range []string{"h2", "h3", "h4", ".title", "a"} {
				for _, timeSel := range []string{"time", ""} {
					for _, summarySel := range []string{"p", ""} {
						rules := WebRules{Item: candidate.selector, Title: titleSel, Link: linkSel, Time: timeSel, Summary: summarySel, MaxPages: 5}
						rs := scoreRule(doc, base, rules)
						if len(rs.items) < 3 || rs.titleRate < 0.95 || rs.linkUnique < 0.9 {
							continue
						}
						rs.score += float64(candidate.count)
						if !found || rs.score > best.score || (rs.score == best.score && len(rs.items) > len(best.items)) {
							best = rs
							found = true
						}
					}
				}
			}
		}
	}
	if !found {
		return WebRules{}, errors.New("web_rules_unmatched")
	}
	rules := best.rules
	for _, nextSel := range []string{"a.next", "a[rel=next]", ".pagination a", "a.more"} {
		if firstNode(doc, nextSel, nil) != nil {
			rules.Next = nextSel
			break
		}
	}
	return rules.normalized(), nil
}

func nodeSelector(n *html.Node) string {
	if n == nil || n.Type != html.ElementNode {
		return ""
	}
	if id := attr(n, "id"); id != "" && len(id) <= 60 {
		return "#" + id
	}
	tag := strings.ToLower(n.Data)
	if tag == "" || tag == "html" || tag == "body" || tag == "main" {
		return ""
	}
	classes := strings.Fields(attr(n, "class"))
	usable := []string{}
	for _, c := range classes {
		if len(c) <= 40 && !strings.ContainsAny(c, ":/[]") {
			usable = append(usable, "."+c)
		}
	}
	if len(usable) > 0 {
		return tag + usable[0]
	}
	// A bare tag is only useful when it is repeated among siblings.
	count := 0
	for s := n.Parent; s != nil; s = s.Parent {
		for c := s.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == html.ElementNode && strings.EqualFold(c.Data, n.Data) {
				count++
			}
		}
		if count > 1 {
			break
		}
	}
	if count > 1 {
		return tag
	}
	return ""
}

func (e *Engine) RepairWeb(ctx context.Context, address string, oldRules WebRules) (WebRules, map[string]any, error) {
	if err := PublicURL(address); err != nil {
		return WebRules{}, nil, err
	}
	data, _, _, err := e.fetchBytes(ctx, address, "", "", "text/html,application/xhtml+xml", MaxPageBytes)
	if err != nil {
		return WebRules{}, nil, err
	}
	return RepairWebRules(data, address, oldRules)
}

func EvaluateWebRules(data []byte, base string, rules WebRules) ([]Item, []string, error) {
	doc, err := parseHTML(data)
	if err != nil {
		return nil, nil, err
	}
	items, warnings := extractWebItems(doc, base, rules)
	return items, warnings, nil
}

func RepairWebRules(data []byte, base string, oldRules WebRules) (WebRules, map[string]any, error) {
	doc, err := parseHTML(data)
	if err != nil {
		return WebRules{}, nil, err
	}
	oldItems, _ := extractWebItems(doc, base, oldRules)
	newRules, err := SuggestRules(data, base)
	if err != nil {
		return WebRules{}, nil, err
	}
	newItems, _ := extractWebItems(doc, base, newRules)
	validation := map[string]any{}
	if err := ValidateRepair(oldItems, newItems, validation); err != nil {
		return WebRules{}, validation, err
	}
	return newRules, validation, nil
}

func ValidateRepair(oldItems, newItems []Item, validation map[string]any) error {
	if len(newItems) < 3 {
		return errors.New("repair_sample_too_small")
	}
	titleOK, unique := 0, map[string]bool{}
	for _, item := range newItems {
		if strings.TrimSpace(item.Title) != "" {
			titleOK++
		}
		if item.URL != "" {
			unique[item.URL] = true
		}
	}
	titleRate := float64(titleOK) / float64(len(newItems))
	uniqueRate := float64(len(unique)) / float64(len(newItems))
	retention := 1.0
	if len(oldItems) > 0 {
		oldSet := map[string]bool{}
		for _, item := range oldItems {
			oldSet[item.URL] = true
		}
		kept := 0
		for _, item := range newItems {
			if oldSet[item.URL] {
				kept++
			}
		}
		retention = float64(kept) / float64(len(oldItems))
	}
	validation["samples"] = len(newItems)
	validation["title_complete_rate"] = titleRate
	validation["link_unique_rate"] = uniqueRate
	validation["old_sample_retention"] = retention
	if titleRate < 0.95 || uniqueRate < 0.90 || retention < 0.80 {
		return fmt.Errorf("repair_validation_failed")
	}
	return nil
}

func (e *Engine) DiscoverFeed(ctx context.Context, pageURL string) (string, error) {
	if err := PublicURL(pageURL); err != nil {
		return "", err
	}
	data, _, _, err := e.fetchBytes(ctx, pageURL, "", "", "text/html,application/xhtml+xml", MaxPageBytes)
	if err != nil {
		return "", err
	}
	doc, err := parseHTML(data)
	if err != nil {
		return "", err
	}
	base, _ := url.Parse(pageURL)
	var found string
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if found != "" {
			return
		}
		if n.Type == html.ElementNode && strings.EqualFold(n.Data, "link") {
			rel := strings.ToLower(attr(n, "rel"))
			typ := strings.ToLower(attr(n, "type"))
			if strings.Contains(rel, "alternate") && (strings.Contains(typ, "rss") || strings.Contains(typ, "atom") || strings.Contains(typ, "xml")) {
				href := strings.TrimSpace(attr(n, "href"))
				if href != "" {
					if u, err := url.Parse(href); err == nil {
						if base != nil {
							u = base.ResolveReference(u)
						}
						if c, err := Canonical(u.String()); err == nil && PublicURL(c) == nil {
							found = c
							return
						}
					}
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	if found == "" {
		return "", errors.New("feed_not_found")
	}
	return found, nil
}
