package collector

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func response(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
}

const sampleWeb = `<html><body><main>
<article class="post"><h2><a href="/p/1?utm_source=home">First Paper</a></h2><time datetime="2026-12-20T10:00:00Z"></time><p>First summary evidence.</p></article>
<article class="post"><h2><a href="/p/2">Second Paper</a></h2><time datetime="2026-12-21T10:00:00Z"></time><p>Second summary evidence.</p></article>
<article class="post"><h2><a href="/p/3">Third Paper</a></h2><time datetime="2026-12-22T10:00:00Z"></time><p>Third summary evidence.</p></article>
<article class="post"><h2><a href="/p/4">Fourth Paper</a></h2><time datetime="2026-12-23T10:00:00Z"></time><p>Fourth summary evidence.</p></article>
<a class="next" href="/page/2">Next</a>
</main></body></html>`

func TestWebRulesAndSuggestion(t *testing.T) {
	rules, err := SuggestRules([]byte(sampleWeb), "https://example.org/news")
	if err != nil {
		t.Fatal(err)
	}
	if rules.Item == "" || rules.Title == "" || rules.Link == "" || rules.Time != "time" || rules.Next != "a.next" {
		t.Fatalf("unexpected suggestion %#v", rules)
	}
	items, warnings, err := EvaluateWebRules([]byte(sampleWeb), "https://example.org/news", rules)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 4 || len(warnings) != 0 {
		t.Fatalf("items=%d warnings=%v", len(items), warnings)
	}
	if items[0].URL != "https://example.org/p/1" || items[0].Title != "First Paper" || items[0].Published == nil || !strings.Contains(items[0].Text, "First summary") {
		t.Fatalf("unexpected item %#v", items[0])
	}
	if _, err := ValidateWebRules(json.RawMessage(`{"item":"article","title":"h2"}`)); err == nil {
		t.Fatal("incomplete rules accepted")
	}
	if _, err := ValidateWebRules(json.RawMessage(`{"item":"article","title":"h2","link":"a:has(b)"}`)); err == nil {
		t.Fatal("unsupported selector accepted")
	}
	if _, err := SuggestRules([]byte(`<html><body><p>no repeated links</p></body></html>`), "https://example.org"); err == nil {
		t.Fatal("unmatched page should fail suggestion")
	}
}

func TestWebFetchPaginationAndRepair(t *testing.T) {
	page1 := sampleWeb
	page2 := `<html><body><article class="post"><h2><a href="/p/5">Fifth Paper</a></h2><time datetime="2026-12-24T10:00:00Z"></time><p>Fifth summary evidence.</p></article></body></html>`
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/page/2" {
			return response(200, page2), nil
		}
		return response(200, page1), nil
	})}
	engine := NewEngineWithClient(client)
	page, err := engine.Fetch(context.Background(), Request{Connector: "web", URL: "https://example.org/news"})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 5 || len(page.Rules) == 0 || page.Fingerprint == "" || !page.Done {
		t.Fatalf("page=%#v", page)
	}
	old := WebRules{Item: "article.post", Title: "h2", Link: "h2 a", Time: "time", Summary: "p", MaxPages: 1}
	repaired, validation, err := RepairWebRules([]byte(sampleWeb), "https://example.org/news", old)
	if err != nil || repaired.Item == "" || validation["samples"].(int) < 3 {
		t.Fatalf("repair=%#v validation=%#v err=%v", repaired, validation, err)
	}
}

func TestGitHubConnectorSample(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "api.github.com" || r.URL.Path != "/repos/acme/tool/releases" {
			t.Fatalf("unexpected URL %s", r.URL.String())
		}
		return response(200, `[{"id":7,"tag_name":"v1.2.0","name":"Release 1.2","html_url":"https://github.com/acme/tool/releases/tag/v1.2.0","body":"Fixes and features","published_at":"2026-12-20T10:00:00Z","author":{"login":"alice"}},{"id":8,"tag_name":"v1.1.0","name":"","html_url":"https://github.com/acme/tool/releases/tag/v1.1.0","body":"","published_at":"2026-12-01T10:00:00Z"}]`), nil
	})}
	engine := NewEngineWithClient(client)
	page, err := engine.Fetch(context.Background(), Request{Connector: "github", URL: "https://github.com/acme/tool"})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 2 || page.Items[0].Key != "release:7" || page.Items[0].Authors[0] != "alice" || page.Items[1].Title != "v1.1.0" || page.Fingerprint == "" {
		t.Fatalf("unexpected page %#v", page)
	}
	client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) { return response(503, ""), nil })
	if _, err := engine.Fetch(context.Background(), Request{Connector: "github", URL: "https://github.com/acme/tool"}); err == nil {
		t.Fatal("github failure accepted")
	} else if he, ok := err.(*HTTPError); !ok || !he.Retryable() {
		t.Fatalf("expected retryable HTTP error, got %v", err)
	}
}

func TestHackerNewsConnectorSample(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/v0/topstories.json":
			return response(200, `[101,102]`), nil
		case "/v0/item/101.json":
			return response(200, `{"id":101,"type":"story","by":"bob","time":1767225600,"title":"Show HN: Database","url":"https://example.org/db?utm_medium=hn","score":42}`), nil
		case "/v0/item/102.json":
			return response(200, `{"id":102,"type":"story","by":"carol","time":1767225600,"title":"Ask HN: Ask","text":"<p>Question body</p>","score":7}`), nil
		default:
			t.Fatalf("unexpected URL %s", r.URL.String())
			return nil, nil
		}
	})}
	engine := NewEngineWithClient(client)
	page, err := engine.Fetch(context.Background(), Request{Connector: "hackernews", URL: "https://news.ycombinator.com/", Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 2 || page.Items[0].Key != "hn:101" || page.Items[0].URL != "https://example.org/db" || page.Items[0].Authors[0] != "bob" {
		t.Fatalf("unexpected page %#v", page)
	}
	if page.Items[1].URL != "https://news.ycombinator.com/item?id=102" || !strings.Contains(page.Items[1].Text, "Question body") {
		t.Fatalf("discussion fallback mismatch %#v", page.Items[1])
	}
}

func TestAcademicConnectorSample(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "dblp.org" || r.URL.Path != "/search/publ/api" || !strings.Contains(r.URL.Query().Get("q"), "conf/vldb") {
			t.Fatalf("unexpected URL %s", r.URL.String())
		}
		return response(200, `{"result":{"hits":{"@total":"1","hit":[{"info":{"title":"A VLDB Paper","year":"2026","venue":"VLDB","key":"conf/vldb/2026/1","url":"https://dblp.org/rec/conf/vldb/2026/1","doi":"10.1000/xyz","authors":{"author":[{"text":"Alice"},{"text":"Bob"}]}}}]}}}`), nil
	})}
	engine := NewEngineWithClient(client)
	page, err := engine.Fetch(context.Background(), Request{Connector: "academic", URL: "https://dblp.org/db/conf/vldb/"})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].URL != "https://doi.org/10.1000/xyz" || len(page.Items[0].Authors) != 2 || page.Items[0].Published == nil {
		t.Fatalf("unexpected page %#v", page)
	}
}
