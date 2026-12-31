package app_test

import (
	"context"
	"fmt"
	"info-radar/internal/app"
	"info-radar/internal/jobs"
	"info-radar/internal/search"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func httpResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
}

func setTransport(s *app.Server, w *jobs.Worker, fn func(*http.Request) (*http.Response, error)) *http.Client {
	c := &http.Client{Transport: transport(fn)}
	s.RSS.Client = c
	w.RSS.Client = c
	return c
}

func TestM2ConnectorsPreviewAndCollect(t *testing.T) {
	h, w, _ := setup(t)
	html := `<html><body><main>
<article class="post"><h2><a href="/p/1">First Web Paper</a></h2><p>First web evidence.</p></article>
<article class="post"><h2><a href="/p/2">Second Web Paper</a></h2><p>Second web evidence.</p></article>
<article class="post"><h2><a href="/p/3">Third Web Paper</a></h2><p>Third web evidence.</p></article>
</main></body></html>`
	feedXML := `<feed xmlns="http://www.w3.org/2005/Atom"><entry><id>arxiv:1</id><title>Arxiv Database Paper</title><link rel="alternate" href="https://arxiv.org/abs/2601.00001"/><summary>Arxiv abstract evidence.</summary><author><name>Ada</name></author></entry></feed>`
	setTransport(h.s, w, func(r *http.Request) (*http.Response, error) {
		switch {
		case r.URL.String() == "https://example.org/news":
			return httpResponse(200, html), nil
		case r.URL.Host == "api.github.com" && strings.HasPrefix(r.URL.Path, "/repos/acme/tool/releases"):
			return httpResponse(200, `[{"id":1,"tag_name":"v1","name":"Tool v1","html_url":"https://github.com/acme/tool/releases/tag/v1","body":"Release notes","published_at":"2026-12-30T10:00:00Z","author":{"login":"alice"}}]`), nil
		case r.URL.Host == "api.github.com" && strings.Contains(r.URL.Path, "broken"):
			return httpResponse(503, ""), nil
		case r.URL.Host == "hacker-news.firebaseio.com" && r.URL.Path == "/v0/topstories.json":
			return httpResponse(200, `[301]`), nil
		case r.URL.Host == "hacker-news.firebaseio.com" && r.URL.Path == "/v0/item/301.json":
			return httpResponse(200, `{"id":301,"type":"story","by":"bob","time":1767225600,"title":"HN Database Story","url":"https://example.org/hn-story"}`), nil
		case r.URL.Host == "dblp.org" && r.URL.Path == "/search/publ/api":
			return httpResponse(200, `{"result":{"hits":{"@total":"1","hit":[{"info":{"title":"VLDB Paper","year":"2026","venue":"VLDB","key":"conf/vldb/2026/1","doi":"10.1000/vldb","authors":{"author":[{"text":"Alice"}]}}}]}}}`), nil
		case r.URL.Host == "export.arxiv.org":
			return httpResponse(200, feedXML), nil
		default:
			t.Fatalf("unexpected request %s", r.URL.String())
			return nil, nil
		}
	})
	// Static web preview suggests rules, then subscription stores version 1.
	web := h.call("POST", "/sources/preview", map[string]any{"url": "https://example.org/news", "connector": "web"}, 200)
	if web["count"].(float64) != 3 || web["rules"] == nil {
		t.Fatalf("web preview %#v", web)
	}
	topic := h.call("POST", "/topics", map[string]string{"name": "Web Topic"}, 201)
	sub := h.call("POST", "/topics/"+topic["id"].(string)+"/subscriptions", map[string]any{"preview_id": web["preview_id"], "initial_days": 30}, 201)
	if sub["connector"] != "web" {
		t.Fatal(sub)
	}
	execute(t, w)
	feed := h.call("GET", "/feed", nil, 200)
	if feed["total"].(float64) != 3 {
		t.Fatalf("web feed %#v", feed)
	}
	sources := h.call("GET", "/sources", nil, 200)
	src := sources["items"].([]any)[0].(map[string]any)
	if src["connector"] != "web" || src["rule_version"].(float64) != 1 {
		t.Fatalf("source %#v", src)
	}
	// Every first-batch connector can be previewed with fixed samples.
	checks := []struct {
		url, connector string
		count          float64
	}{
		{"https://github.com/acme/tool", "github", 1},
		{"https://news.ycombinator.com/", "hackernews", 1},
		{"https://dblp.org/db/conf/vldb/", "academic", 1},
		{"https://export.arxiv.org/api/query?search_query=all:database", "arxiv", 1},
	}
	for _, c := range checks {
		out := h.call("POST", "/sources/preview", map[string]any{"url": c.url, "connector": c.connector}, 200)
		if out["count"].(float64) != c.count {
			t.Fatalf("preview %v => %#v", c, out)
		}
	}
	// Fixed failure cases: bad rules and upstream failure.
	h.call("POST", "/sources/preview", map[string]any{"url": "https://example.org/news", "connector": "web", "rules": map[string]string{"item": "article"}}, 422)
	h.call("POST", "/sources/preview", map[string]any{"url": "https://github.com/acme/broken", "connector": "github"}, 422)
}

type fakeSearchProvider struct {
	mu      sync.Mutex
	name    string
	calls   int
	queries []string
	handler func(string) []search.Result
}

func (f *fakeSearchProvider) Name() string     { return f.name }
func (f *fakeSearchProvider) Configured() bool { return true }
func (f *fakeSearchProvider) Search(ctx context.Context, query string, w search.Window) (search.Response, error) {
	f.mu.Lock()
	f.calls++
	f.queries = append(f.queries, query)
	f.mu.Unlock()
	items := []search.Result{}
	if f.handler != nil {
		items = f.handler(query)
	}
	return search.Response{Provider: f.name, Query: query, Items: items, Duration: time.Millisecond}, nil
}
func (f *fakeSearchProvider) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func TestM2SearchRoutingMultiRoundAndZeroUnauthorizedCalls(t *testing.T) {
	h, w, fake := setup(t)
	brave := &fakeSearchProvider{name: "brave", handler: func(q string) []search.Result {
		switch q {
		case "q1":
			return []search.Result{{Title: "Result One", URL: "https://example.org/r1", Snippet: "Evidence one"}, {Title: "Result Two", URL: "https://example.org/r2", Snippet: "Evidence two"}}
		case "q2":
			return []search.Result{{Title: "Result Two", URL: "https://example.org/r2", Snippet: "Evidence two"}, {Title: "Result Three", URL: "https://example.org/r3", Snippet: "Evidence three"}}
		case "q3":
			return []search.Result{{Title: "Result Three", URL: "https://example.org/r3", Snippet: "Evidence three"}}
		}
		return nil
	}}
	tavily := &fakeSearchProvider{name: "tavily", handler: func(q string) []search.Result {
		return []search.Result{{Title: "Forbidden", URL: "https://example.org/forbidden", Snippet: "must not run"}}
	}}
	h.s.Search.Register(brave)
	h.s.Search.Register(tavily)
	fake.planResponses = []string{
		`{"queries":[{"provider":"brave","query":"q1","purpose":"gap one"},{"provider":"tavily","query":"forbidden","purpose":"unauthorized"}]}`,
		`{"queries":[{"provider":"brave","query":"q2","purpose":"gap two"}]}`,
		`{"queries":[{"provider":"brave","query":"q3","purpose":"gap three"}]}`,
	}
	topic := h.call("POST", "/topics", map[string]any{"name": "Searching", "allowed_providers": []string{"brave"}, "search_mode": "multi_round"}, 201)
	run := h.call("POST", "/runs", map[string]string{"topic_id": topic["id"].(string), "kind": "search"}, 202)
	execute(t, w)
	detail := h.call("GET", "/runs/"+run["run_id"].(string), nil, 200)
	if detail["status"] != "succeeded" {
		t.Fatalf("search run %#v", detail)
	}
	result := detail["result"].(map[string]any)
	if result["queries"].(float64) != 3 || result["rounds"].(float64) != 3 || result["unique_candidates"].(float64) != 3 || result["rejected_queries"].(float64) < 1 {
		t.Fatalf("unexpected result %#v", result)
	}
	if brave.count() != 3 || tavily.count() != 0 {
		t.Fatalf("routing failed brave=%d tavily=%d", brave.count(), tavily.count())
	}
	var rows, forbidden int
	h.db.QueryRow(`SELECT count(*) FROM search_query WHERE provider='brave'`).Scan(&rows)
	h.db.QueryRow(`SELECT count(*) FROM search_query WHERE provider='tavily'`).Scan(&forbidden)
	if rows != 3 || forbidden != 0 {
		t.Fatalf("search_query brave=%d tavily=%d", rows, forbidden)
	}
	var articles, occurrences int
	h.db.QueryRow(`SELECT count(*) FROM article`).Scan(&articles)
	h.db.QueryRow(`SELECT count(*) FROM occurrence o JOIN source s ON s.id=o.source_id WHERE s.connector='search'`).Scan(&occurrences)
	if articles != 3 || occurrences != 3 {
		t.Fatalf("articles=%d occurrences=%d", articles, occurrences)
	}
	feed := h.call("GET", "/feed", nil, 200)
	if feed["total"].(float64) != 3 {
		t.Fatalf("feed %#v", feed)
	}
	// Empty provider whitelist must make zero provider calls.
	empty := h.call("POST", "/topics", map[string]any{"name": "No Providers"}, 201)
	run2 := h.call("POST", "/runs", map[string]string{"topic_id": empty["id"].(string), "kind": "search"}, 202)
	execute(t, w)
	detail2 := h.call("GET", "/runs/"+run2["run_id"].(string), nil, 200)
	if detail2["status"] != "succeeded" || detail2["result"].(map[string]any)["skipped"] != true {
		t.Fatalf("empty whitelist %#v", detail2)
	}
	if brave.count() != 3 || tavily.count() != 0 {
		t.Fatal("empty whitelist called a provider")
	}
}

func TestM2SearchQueryCapsAndDedupe(t *testing.T) {
	h, w, fake := setup(t)
	provider := &fakeSearchProvider{name: "brave", handler: func(q string) []search.Result {
		return []search.Result{{Title: q, URL: "https://example.org/" + q, Snippet: "Evidence " + q}}
	}}
	h.s.Search.Register(provider)
	fake.planResponses = []string{
		`{"queries":[{"provider":"brave","query":"q1","purpose":"p"},{"provider":"brave","query":"q2","purpose":"p"},{"provider":"brave","query":"q3","purpose":"p"},{"provider":"brave","query":"q4","purpose":"p"},{"provider":"brave","query":"q5","purpose":"p"},{"provider":"brave","query":"q6","purpose":"p"},{"provider":"brave","query":"q7","purpose":"p"},{"provider":"brave","query":"q8","purpose":"p"}]}`,
		`{"queries":[{"provider":"brave","query":"q1","purpose":"duplicate"}]}`,
	}
	topic := h.call("POST", "/topics", map[string]any{"name": "Capped", "allowed_providers": []string{"brave"}, "search_mode": "multi_round"}, 201)
	run := h.call("POST", "/runs", map[string]string{"topic_id": topic["id"].(string), "kind": "search"}, 202)
	execute(t, w)
	detail := h.call("GET", "/runs/"+run["run_id"].(string), nil, 200)
	result := detail["result"].(map[string]any)
	if result["queries"].(float64) != 6 || provider.count() != 6 {
		t.Fatalf("caps failed result=%#v calls=%d", result, provider.count())
	}
}

func TestM2DiscoveryCandidatesRequireConfirmation(t *testing.T) {
	h, w, _ := setup(t)
	provider := &fakeSearchProvider{name: "brave", handler: func(q string) []search.Result {
		return []search.Result{
			{Title: "A1", URL: "https://site-a.example/post1", Snippet: "A1"},
			{Title: "A2", URL: "https://site-a.example/post2", Snippet: "A2"},
			{Title: "B1", URL: "https://site-b.example/x", Snippet: "B1"},
		}
	}}
	h.s.Search.Register(provider)
	setTransport(h.s, w, func(r *http.Request) (*http.Response, error) {
		switch r.URL.String() {
		case "https://site-a.example/":
			return httpResponse(200, `<html><head><link rel="alternate" type="application/rss+xml" href="/feed.xml"></head><body>site</body></html>`), nil
		case "https://site-a.example/feed.xml":
			return httpResponse(200, `<rss><channel><item><guid>a-1</guid><link>https://site-a.example/post1</link><title>Site A Post</title><description>Site A evidence.</description></item></channel></rss>`), nil
		default:
			t.Fatalf("unexpected request %s", r.URL.String())
			return nil, nil
		}
	})
	topic := h.call("POST", "/topics", map[string]any{"name": "Discovery", "allowed_providers": []string{"brave"}, "search_mode": "static", "search_queries": []string{"database"}}, 201)
	run := h.call("POST", "/runs", map[string]string{"topic_id": topic["id"].(string), "kind": "discovery"}, 202)
	execute(t, w)
	detail := h.call("GET", "/runs/"+run["run_id"].(string), nil, 200)
	if detail["status"] != "succeeded" || detail["result"].(map[string]any)["discovery"] != true {
		t.Fatalf("discovery run %#v", detail)
	}
	candidates := h.call("GET", "/source-candidates?topic_id="+topic["id"].(string), nil, 200)
	if len(candidates["items"].([]any)) != 2 {
		t.Fatalf("candidates %#v", candidates)
	}
	var subs, articles int
	h.db.QueryRow(`SELECT count(*) FROM topic_source`).Scan(&subs)
	h.db.QueryRow(`SELECT count(*) FROM article`).Scan(&articles)
	if subs != 0 || articles != 0 {
		t.Fatal("discovery auto-subscribed or ingested")
	}
	var siteA string
	for _, raw := range candidates["items"].([]any) {
		c := raw.(map[string]any)
		if c["url"] == "https://site-a.example/" {
			siteA = c["id"].(string)
			if len(c["sample_links"].([]any)) != 2 {
				t.Fatalf("sample links %#v", c)
			}
		}
	}
	if siteA == "" {
		t.Fatal("site-a candidate missing")
	}
	sub := h.call("POST", "/source-candidates/"+siteA+"/subscribe", map[string]any{"initial_days": 7}, 201)
	if sub["connector"] != "rss" {
		t.Fatalf("candidate subscription %#v", sub)
	}
	execute(t, w)
	feed := h.call("GET", "/feed", nil, 200)
	if feed["total"].(float64) != 1 {
		t.Fatalf("candidate feed %#v", feed)
	}
	candidates = h.call("GET", "/source-candidates?topic_id="+topic["id"].(string), nil, 200)
	for _, raw := range candidates["items"].([]any) {
		c := raw.(map[string]any)
		if c["id"] == siteA && c["state"] != "subscribed" {
			t.Fatalf("candidate state %#v", c)
		}
	}
}

func TestM2BackfillDoesNotAdvanceIncrementalCursor(t *testing.T) {
	h, w, fake := setup(t)
	oldPub := time.Now().AddDate(0, 0, -20)
	newPub := time.Now().AddDate(0, 0, -1)
	feedXML := fmt.Sprintf(`<rss><channel>
<item><guid>old-1</guid><link>https://example.org/old</link><title>Old Paper</title><pubDate>%s</pubDate><description>Old evidence.</description></item>
<item><guid>new-1</guid><link>https://example.org/new</link><title>New Paper</title><pubDate>%s</pubDate><description>New evidence.</description></item>
</channel></rss>`, oldPub.Format(time.RFC1123Z), newPub.Format(time.RFC1123Z))
	setTransport(h.s, w, func(r *http.Request) (*http.Response, error) {
		return httpResponse(200, feedXML), nil
	})
	topic := h.call("POST", "/topics", map[string]string{"name": "Backfill"}, 201)
	preview := h.call("POST", "/sources/preview", map[string]string{"url": "https://example.org/rss"}, 200)
	h.call("POST", "/topics/"+topic["id"].(string)+"/subscriptions", map[string]any{"preview_id": preview["preview_id"], "initial_days": 7}, 201)
	execute(t, w)
	if feed := h.call("GET", "/feed", nil, 200); feed["total"].(float64) != 1 {
		t.Fatalf("initial feed %#v", feed)
	}
	var before []byte
	h.db.QueryRow(`SELECT checkpoint FROM topic_source`).Scan(&before)
	backfill := h.call("POST", "/runs", map[string]any{
		"topic_id": topic["id"].(string), "kind": "backfill",
		"range": map[string]string{"start": oldPub.Add(-24 * time.Hour).Format(time.RFC3339), "end": oldPub.Add(24 * time.Hour).Format(time.RFC3339)},
	}, 202)
	execute(t, w)
	detail := h.call("GET", "/runs/"+backfill["run_id"].(string), nil, 200)
	if detail["status"] != "succeeded" {
		t.Fatalf("backfill run %#v", detail)
	}
	var after []byte
	h.db.QueryRow(`SELECT checkpoint FROM topic_source`).Scan(&after)
	if string(before) != string(after) {
		t.Fatalf("backfill advanced checkpoint: before=%s after=%s", before, after)
	}
	var origin string
	if err := h.db.QueryRow(`SELECT origin FROM topic_article WHERE article_id=(SELECT id FROM article WHERE canonical_url='https://example.org/old')`).Scan(&origin); err != nil || origin != "backfill" {
		t.Fatalf("backfill origin=%s err=%v", origin, err)
	}
	if feed := h.call("GET", "/feed", nil, 200); feed["total"].(float64) != 2 {
		t.Fatalf("backfill feed %#v", feed)
	}
	callsBefore := fake.calls
	h.call("POST", "/runs", map[string]string{"topic_id": topic["id"].(string), "kind": "subscription"}, 202)
	execute(t, w)
	if fake.calls != callsBefore {
		t.Fatalf("repeated subscription called model again: %d -> %d", callsBefore, fake.calls)
	}
	var articles int
	h.db.QueryRow(`SELECT count(*) FROM article`).Scan(&articles)
	if articles != 2 {
		t.Fatalf("duplicate articles %d", articles)
	}
}

func TestM2SearchFiltersAndFilteredRestore(t *testing.T) {
	h, w, _ := setup(t)
	now := time.Now()
	feedXML := fmt.Sprintf(`<rss><channel>
<item><guid>s1</guid><link>https://example.org/s1</link><title>First Database</title><pubDate>%s</pubDate><author>Alice</author><description>First evidence.</description></item>
<item><guid>s2</guid><link>https://example.org/s2</link><title>Second Storage</title><pubDate>%s</pubDate><author>Bob</author><description>Second evidence.</description></item>
</channel></rss>`, now.Add(-2*time.Hour).Format(time.RFC1123Z), now.Add(-1*time.Hour).Format(time.RFC1123Z))
	setTransport(h.s, w, func(r *http.Request) (*http.Response, error) { return httpResponse(200, feedXML), nil })
	topic := h.call("POST", "/topics", map[string]string{"name": "Searchable"}, 201)
	preview := h.call("POST", "/sources/preview", map[string]string{"url": "https://example.org/rss"}, 200)
	h.call("POST", "/topics/"+topic["id"].(string)+"/subscriptions", map[string]any{"preview_id": preview["preview_id"], "initial_days": 7}, 201)
	execute(t, w)
	feed := h.call("GET", "/feed", nil, 200)
	if feed["total"].(float64) != 2 {
		t.Fatalf("feed %#v", feed)
	}
	card := feed["items"].([]any)[0].(map[string]any)
	articleID := card["article_id"].(string)
	h.call("PATCH", "/articles/"+articleID+"/state", map[string]any{"state": "read", "saved": true}, 200, "If-Match", "0")
	sources := h.call("GET", "/sources", nil, 200)
	sourceID := sources["items"].([]any)[0].(map[string]any)["source_id"].(string)
	for _, path := range []string{
		"/search?q=研究", "/search?label=paper", "/search?source_id=" + sourceID,
		"/search?origin=backfill", "/search?from=" + now.Add(-24*time.Hour).UTC().Format(time.RFC3339) + "&to=" + now.Add(time.Hour).UTC().Format(time.RFC3339),
	} {
		out := h.call("GET", path, nil, 200)
		if out["total"].(float64) != 2 {
			t.Fatalf("%s => %#v", path, out)
		}
	}
	if out := h.call("GET", "/search?q=Alice", nil, 200); out["total"].(float64) != 1 {
		t.Fatalf("author search %#v", out)
	}
	if out := h.call("GET", "/search?saved=true", nil, 200); out["total"].(float64) != 1 {
		t.Fatalf("saved search %#v", out)
	}
	if out := h.call("GET", "/search?state=read", nil, 200); out["total"].(float64) != 1 {
		t.Fatalf("state search %#v", out)
	}
	if out := h.call("GET", "/search?max_score=1", nil, 200); out["total"].(float64) != 0 {
		t.Fatalf("score filter %#v", out)
	}
	page1 := h.call("GET", "/search?limit=1", nil, 200)
	if page1["next_cursor"] == nil {
		t.Fatal("missing cursor")
	}
	page2 := h.call("GET", "/search?limit=1&cursor="+page1["next_cursor"].(string), nil, 200)
	if len(page2["items"].([]any)) != 1 {
		t.Fatalf("page2 %#v", page2)
	}
	h.call("GET", "/search?limit=1&saved=true&cursor="+page1["next_cursor"].(string), nil, 409)
	if _, err := h.db.Exec(`UPDATE topic_article SET visibility='filtered',filter_reason='测试过滤' WHERE topic_id=$1 AND article_id=$2`, topic["id"].(string), articleID); err != nil {
		t.Fatal(err)
	}
	filtered := h.call("GET", "/filtered", nil, 200)
	if len(filtered["items"].([]any)) != 1 {
		t.Fatalf("filtered %#v", filtered)
	}
	if feed := h.call("GET", "/feed", nil, 200); feed["total"].(float64) != 1 {
		t.Fatalf("filtered feed %#v", feed)
	}
	h.call("POST", "/filtered/"+articleID+"/restore", map[string]any{}, 200)
	if filtered := h.call("GET", "/filtered", nil, 200); len(filtered["items"].([]any)) != 0 {
		t.Fatalf("filtered after restore %#v", filtered)
	}
	if feed := h.call("GET", "/feed", nil, 200); feed["total"].(float64) != 2 {
		t.Fatalf("feed after restore %#v", feed)
	}
}

func TestM2RulesRepairApplyAndRollback(t *testing.T) {
	h, w, _ := setup(t)
	var body string
	body = `<html><body>
<article class="entry"><h2><a href="/e/1">Entry One</a></h2><p>Entry one evidence.</p></article>
<article class="entry"><h2><a href="/e/2">Entry Two</a></h2><p>Entry two evidence.</p></article>
<article class="entry"><h2><a href="/e/3">Entry Three</a></h2><p>Entry three evidence.</p></article>
</body></html>`
	setTransport(h.s, w, func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://example.org/list" {
			t.Fatalf("unexpected request %s", r.URL.String())
		}
		return httpResponse(200, body), nil
	})
	rules := map[string]any{"item": "article.entry", "title": "h2", "link": "h2 a", "summary": "p", "max_pages": 1}
	preview := h.call("POST", "/sources/preview", map[string]any{"url": "https://example.org/list", "connector": "web", "rules": rules}, 200)
	if preview["count"].(float64) != 3 {
		t.Fatalf("preview %#v", preview)
	}
	topic := h.call("POST", "/topics", map[string]string{"name": "Rules"}, 201)
	h.call("POST", "/topics/"+topic["id"].(string)+"/subscriptions", map[string]any{"preview_id": preview["preview_id"], "initial_days": 30}, 201)
	execute(t, w)
	sources := h.call("GET", "/sources", nil, 200)
	sourceID := sources["items"].([]any)[0].(map[string]any)["source_id"].(string)
	// The page structure changes; old rules match zero items, worker repairs to version 2.
	body = `<html><body>
<article class="post"><h2><a href="/p/4">Post Four</a></h2><p>Post four evidence.</p></article>
<article class="post"><h2><a href="/p/5">Post Five</a></h2><p>Post five evidence.</p></article>
<article class="post"><h2><a href="/p/6">Post Six</a></h2><p>Post six evidence.</p></article>
</body></html>`
	h.call("POST", "/runs", map[string]string{"topic_id": topic["id"].(string), "kind": "subscription"}, 202)
	execute(t, w)
	if feed := h.call("GET", "/feed", nil, 200); feed["total"].(float64) != 6 {
		t.Fatalf("repaired feed %#v", feed)
	}
	versions := h.call("GET", "/sources/"+sourceID+"/rules", nil, 200)
	items := versions["items"].([]any)
	if len(items) != 2 || items[0].(map[string]any)["version"].(float64) != 2 || items[0].(map[string]any)["active"] != true {
		t.Fatalf("versions %#v", versions)
	}
	// Preview and apply a new rule version, then roll back.
	newRules := map[string]any{"item": "article.post", "title": "h2", "link": "h2 a", "max_pages": 1}
	previewOut := h.call("POST", "/sources/"+sourceID+"/rules/preview", map[string]any{"rules": newRules}, 200)
	if previewOut["count"].(float64) != 3 || previewOut["validation"].(map[string]any)["title_complete_rate"].(float64) < 0.95 {
		t.Fatalf("rules preview %#v", previewOut)
	}
	applied := h.call("POST", "/sources/"+sourceID+"/rules", map[string]any{"rules": newRules}, 200)
	if applied["version"].(float64) != 3 {
		t.Fatalf("apply rules %#v", applied)
	}
	rolled := h.call("POST", "/sources/"+sourceID+"/rules/rollback", map[string]any{}, 200)
	if rolled["version"].(float64) != 2 {
		t.Fatalf("rollback %#v", rolled)
	}
}

func TestM2SchedulesKindsAndPreview(t *testing.T) {
	h, w, _ := setup(t)
	provider := &fakeSearchProvider{name: "brave"}
	h.s.Search.Register(provider)
	topic := h.call("POST", "/topics", map[string]any{"name": "Scheduled Search", "allowed_providers": []string{"brave"}, "search_mode": "dynamic", "search_interval_minutes": 1}, 201)
	schedules := h.call("GET", "/schedules", nil, 200)
	kinds := map[string]map[string]any{}
	for _, raw := range schedules["items"].([]any) {
		sc := raw.(map[string]any)
		if sc["topic_id"] == topic["id"] {
			kinds[sc["kind"].(string)] = sc
		}
	}
	if len(kinds) != 5 || kinds["subscription"] == nil || kinds["search"] == nil || kinds["discovery"] == nil || kinds["top10"] == nil || kinds["brief"] == nil {
		t.Fatalf("schedules %#v", kinds)
	}
	if kinds["search"]["enabled"] != true || kinds["discovery"]["enabled"] != false || kinds["top10"]["enabled"] != true || kinds["brief"]["enabled"] != true {
		t.Fatalf("schedule flags %#v", kinds)
	}
	if _, err := h.db.Exec(`UPDATE schedule SET next_run_at=now()-interval '1 second' WHERE topic_id=$1 AND kind='search'`, topic["id"]); err != nil {
		t.Fatal(err)
	}
	if err := w.Schedule(context.Background()); err != nil {
		t.Fatal(err)
	}
	runs := h.call("GET", "/runs", nil, 200)
	foundSearch := false
	for _, raw := range runs["items"].([]any) {
		r := raw.(map[string]any)
		if r["topic_id"] == topic["id"] && r["kind"] == "search" {
			foundSearch = true
		}
	}
	if !foundSearch {
		t.Fatalf("search schedule did not create run: %#v", runs)
	}
	preview := h.call("POST", "/schedules/preview", map[string]any{"interval_minutes": 60, "timezone": "Asia/Shanghai", "count": 3}, 200)
	if len(preview["items"].([]any)) != 3 {
		t.Fatalf("schedule preview %#v", preview)
	}
}
