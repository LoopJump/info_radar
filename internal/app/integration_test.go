package app_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"info-radar/internal/app"
	"info-radar/internal/auth"
	"info-radar/internal/collector"
	"info-radar/internal/jobs"
	"info-radar/internal/model"
	"info-radar/internal/search"
	"info-radar/internal/testutil"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeModel struct {
	mu              sync.Mutex
	calls           int
	planResponses   []string
	planIndex       int
	relevanceScores []float64
	relevanceIndex  int
	eventResponses  []string
	eventIndex      int
	eventFn         func(any) string
	deepResponse    string
	briefFn         func(any) string
}

func (f *fakeModel) Complete(ctx context.Context, instruction string, input any) (model.Result, error) {
	f.mu.Lock()
	f.calls++
	n := 10
	content := `{"title_zh":"数据库研究","summary_zh":"研究描述了一种数据库方法。","labels":["Paper"],"importance":80,"quality":75,"reason":"摘要提供方法说明","evidence":[1],"basis":"abstract"}`
	if strings.Contains(instruction, "queries") {
		if len(f.planResponses) > 0 {
			idx := f.planIndex
			if idx >= len(f.planResponses) {
				idx = len(f.planResponses) - 1
			}
			content = f.planResponses[idx]
			f.planIndex++
		} else {
			content = `{"queries":[]}`
		}
	} else if strings.Contains(instruction, "relevance") {
		score := 90.0
		if len(f.relevanceScores) > 0 {
			idx := f.relevanceIndex
			if idx >= len(f.relevanceScores) {
				idx = len(f.relevanceScores) - 1
			}
			score = f.relevanceScores[idx]
			f.relevanceIndex++
		}
		content = fmt.Sprintf(`{"relevance":%v,"reason":"符合数据库主题","confidence":0.95}`, score)
	} else if strings.Contains(instruction, "事件比较") {
		content = `{"relation":"independent","candidate_id":"","delta":"独立事件"}`
		if f.eventFn != nil {
			content = f.eventFn(input)
		} else if len(f.eventResponses) > 0 {
			idx := f.eventIndex
			if idx >= len(f.eventResponses) {
				idx = len(f.eventResponses) - 1
			}
			content = f.eventResponses[idx]
			f.eventIndex++
		}
	} else if strings.Contains(instruction, "深度分析") {
		content = `{"background":"问题背景","method":"方法说明","evidence":"证据说明","limitations":"局限说明","related":["相关条目"],"evidence_refs":[1],"basis":"full"}`
		if f.deepResponse != "" {
			content = f.deepResponse
		}
	} else if strings.Contains(instruction, "简报") {
		content = `{"summary":"本期简报摘要","claims":[{"text":"关键进展","article_ids":["A1"]}]}`
		if f.briefFn != nil {
			content = f.briefFn(input)
		}
	} else if strings.Contains(instruction, "interests") {
		content = `{"interests":["Database"],"exclude":[],"questions":[]}`
	}
	f.mu.Unlock()
	return model.Result{Content: json.RawMessage(content), Model: "fixture", Usage: &model.Usage{Prompt: &n, Completion: &n}, Latency: time.Millisecond}, nil
}

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type harness struct {
	t       *testing.T
	s       *app.Server
	db      *sql.DB
	cookie  *http.Cookie
	csrf    string
	counter int
}

func (h *harness) call(method, path string, body any, status int, headers ...string) map[string]any {
	h.t.Helper()
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(method, "http://127.0.0.1:8080/api/v1"+path, strings.NewReader(string(b)))
	req.Header.Set("Origin", "http://127.0.0.1:8080")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", h.csrf)
	h.counter++
	req.Header.Set("Idempotency-Key", fmt.Sprintf("test-key-%d", h.counter))
	if h.cookie != nil {
		req.AddCookie(h.cookie)
	}
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	res := httptest.NewRecorder()
	h.s.ServeHTTP(res, req)
	if res.Code != status {
		h.t.Fatalf("%s %s status=%d want=%d body=%s", method, path, res.Code, status, res.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
		h.t.Fatal(err)
	}
	if method == "POST" && path == "/session" && status == 200 {
		h.cookie = res.Result().Cookies()[0]
		h.csrf = out["csrf_token"].(string)
	}
	return out
}
func setup(t *testing.T) (*harness, *jobs.Worker, *fakeModel) {
	db := testutil.DB(t)
	hash, err := auth.Hash("test password long enough")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO admin_account(password_hash) VALUES($1)`, hash); err != nil {
		t.Fatal(err)
	}
	s := app.New(db, app.Config{Origin: "http://127.0.0.1:8080", Model: "fixture"})
	rss := collector.New()
	rss.Client = &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Etag": []string{"feed-v1"}}, Request: r, Body: io.NopCloser(strings.NewReader(`<rss><channel><item><guid>paper-1</guid><link>https://example.org/paper1?utm_source=rss</link><title>Database Paper</title><description>RAW_BODY_DO_NOT_PERSIST_827 explains a database method.</description></item><item><guid>paper-2</guid><link>https://example.org/paper2</link><title>Another Database Paper</title><description>RAW_BODY_DO_NOT_PERSIST_827 compares storage algorithms.</description></item></channel></rss>`))}, nil
	})}
	s.RSS = rss
	fake := &fakeModel{}
	reg := search.NewRegistry()
	s.Search = reg
	w := &jobs.Worker{DB: db, RSS: rss, Search: reg, Gateway: &model.Gateway{DB: db, Client: fake, Model: "fixture"}}
	h := &harness{t: t, s: s, db: db}
	h.call("POST", "/session", map[string]string{"password": "test password long enough"}, 200)
	return h, w, fake
}
func execute(t *testing.T, w *jobs.Worker) {
	t.Helper()
	r, err := w.Claim(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	w.Execute(context.Background(), r)
}
func TestM1EndToEnd(t *testing.T) {
	h, w, fake := setup(t)
	h.call("POST", "/topics", map[string]any{"name": "denied"}, 403, "X-CSRF-Token", "wrong")
	h.call("POST", "/topics", map[string]any{"name": "denied"}, 403, "Origin", "https://evil.example")
	body := map[string]any{"name": "Database", "description": "Database research", "interests": []string{"Database"}, "interval_minutes": 1}
	topic := h.call("POST", "/topics", body, 201, "Idempotency-Key", "same-topic-key")
	id := topic["id"].(string)
	replay := h.call("POST", "/topics", body, 201, "Idempotency-Key", "same-topic-key")
	if replay["id"] != id {
		t.Fatal("idempotency failed")
	}
	h.call("POST", "/topics", map[string]string{"name": "different"}, 409, "Idempotency-Key", "same-topic-key")
	preview := h.call("POST", "/sources/preview", map[string]string{"url": "https://example.org/rss"}, 200)
	sub := h.call("POST", "/topics/"+id+"/subscriptions", map[string]any{"preview_id": preview["preview_id"], "initial_days": 7}, 201)
	before := h.call("GET", "/feed", nil, 200)
	if len(before["items"].([]any)) != 0 {
		t.Fatal("unprocessed content visible")
	}
	execute(t, w)
	run := h.call("GET", "/runs/"+sub["run_id"].(string), nil, 200)
	if run["status"] != "succeeded" {
		t.Fatal(run)
	}
	feed := h.call("GET", "/feed?limit=1", nil, 200)
	if len(feed["items"].([]any)) != 1 || feed["total"].(float64) != 2 || feed["next_cursor"] == nil {
		t.Fatal(feed)
	}
	card := feed["items"].([]any)[0].(map[string]any)
	article := card["article_id"].(string)
	initial := h.call("GET", "/articles/"+article, nil, 200)
	if initial["state"] != "unseen" || initial["saved"] != false || initial["revision"].(float64) != 0 {
		t.Fatal("initial reading state mismatch", initial)
	}
	h.call("PATCH", "/articles/"+article+"/state", map[string]any{"state": "read", "saved": true}, 200, "If-Match", "0")
	h.call("PATCH", "/articles/"+article+"/state", map[string]string{"state": "seen"}, 412, "If-Match", "0")
	h.call("PATCH", "/articles/"+article+"/state", map[string]string{"state": "seen"}, 200, "If-Match", "1")
	detail := h.call("GET", "/articles/"+article, nil, 200)
	if detail["state"] != "read" || detail["saved"] != true {
		t.Fatal("automatic state regressed", detail)
	}
	h.call("GET", "/feed?limit=1&cursor="+feed["next_cursor"].(string), nil, 200)
	h.call("GET", "/feed?limit=1&saved=true&cursor="+feed["next_cursor"].(string), nil, 409)
	h.call("POST", "/runs", map[string]string{"kind": "subscription", "topic_id": id}, 202)
	execute(t, w)
	if fake.calls != 5 {
		t.Fatalf("duplicate calls=%d want=5", fake.calls)
	}
	topic2 := h.call("POST", "/topics", map[string]string{"name": "Database Two"}, 201)
	h.call("POST", "/topics/"+topic2["id"].(string)+"/subscriptions", map[string]any{"preview_id": preview["preview_id"]}, 201)
	execute(t, w)
	if fake.calls != 7 {
		t.Fatalf("shared analysis repeated: calls=%d", fake.calls)
	}
	saved := h.call("GET", "/feed?saved=true", nil, 200)
	if saved["total"].(float64) != 1 {
		t.Fatal("cross-topic feed duplicates", saved)
	}
	usage := h.call("GET", "/usage", nil, 200)
	if len(usage["items"].([]any)) != 7 {
		t.Fatal("usage calls mismatch")
	}
	var articles, occurrences int
	h.db.QueryRow(`SELECT count(*) FROM article`).Scan(&articles)
	h.db.QueryRow(`SELECT count(*) FROM occurrence`).Scan(&occurrences)
	if articles != 2 || occurrences != 2 {
		t.Fatal(articles, occurrences)
	}
	for _, table := range []string{"article", "run", "run_step", "usage_call", "source_preview", "feed_snapshot"} {
		rows, err := h.db.Query(`SELECT row_to_json(t)::text FROM ` + table + ` t`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var text string
			rows.Scan(&text)
			if strings.Contains(text, "RAW_BODY_DO_NOT_PERSIST_827") {
				t.Fatalf("raw text leaked into %s", table)
			}
		}
		rows.Close()
	}
	h.call("DELETE", "/session", nil, 200)
	h.call("GET", "/topics", nil, 401)
}
func TestSchedulerAndFencing(t *testing.T) {
	h, w, _ := setup(t)
	topic := h.call("POST", "/topics", map[string]string{"name": "Scheduled"}, 201)
	id := topic["id"].(string)
	if _, err := h.db.Exec(`UPDATE schedule SET next_run_at=now()-interval '5 hours' WHERE topic_id=$1 AND kind='subscription'`, id); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- w.Schedule(context.Background()) }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	var count int
	h.db.QueryRow(`SELECT count(*) FROM run`).Scan(&count)
	if count != 1 {
		t.Fatalf("schedule duplicated: %d", count)
	}
	old, err := w.Claim(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.Exec(`UPDATE run SET lease_until=now()-interval '1 second' WHERE id=$1`, old.ID); err != nil {
		t.Fatal(err)
	}
	newRun, err := w.Claim(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if newRun.Fence <= old.Fence {
		t.Fatal("fence not incremented")
	}
	tx, err := h.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := jobs.Fence(context.Background(), tx, old); err != jobs.ErrLease {
		t.Fatal("stale worker accepted", err)
	}
	tx.Rollback()
	w.Execute(context.Background(), newRun)
}
func TestNewOnlyBaseline(t *testing.T) {
	h, w, fake := setup(t)
	topic := h.call("POST", "/topics", map[string]string{"name": "New only"}, 201)
	preview := h.call("POST", "/sources/preview", map[string]string{"url": "https://example.org/rss"}, 200)
	h.call("POST", "/topics/"+topic["id"].(string)+"/subscriptions", map[string]any{"preview_id": preview["preview_id"], "initial_days": 0}, 201)
	execute(t, w)
	var count int
	h.db.QueryRow(`SELECT count(*) FROM article`).Scan(&count)
	if count != 0 || fake.calls != 0 {
		t.Fatal("new-only imported baseline", count, fake.calls)
	}
}

type unavailableModel struct{}

func (unavailableModel) Complete(context.Context, string, any) (model.Result, error) {
	return model.Result{}, &model.HTTPError{Status: 429, After: 2 * time.Minute}
}
func TestFailureKeepsPendingAndHonorsRetry(t *testing.T) {
	h, w, _ := setup(t)
	w.Gateway.Client = unavailableModel{}
	topic := h.call("POST", "/topics", map[string]string{"name": "Failure"}, 201)
	preview := h.call("POST", "/sources/preview", map[string]string{"url": "https://example.org/rss"}, 200)
	sub := h.call("POST", "/topics/"+topic["id"].(string)+"/subscriptions", map[string]any{"preview_id": preview["preview_id"]}, 201)
	execute(t, w)
	var status string
	var wait float64
	if err := h.db.QueryRow(`SELECT status,extract(epoch FROM available_at-now()) FROM run WHERE id=$1`, sub["run_id"]).Scan(&status, &wait); err != nil {
		t.Fatal(err)
	}
	if status != "queued" || wait < 115 {
		t.Fatal(status, wait)
	}
	feed := h.call("GET", "/feed", nil, 200)
	if feed["total"].(float64) != 0 || feed["pending_count"].(float64) != 2 {
		t.Fatal("failure became visible", feed)
	}
	var checkpoint []byte
	h.db.QueryRow(`SELECT checkpoint FROM topic_source WHERE id=$1`, sub["id"]).Scan(&checkpoint)
	if len(checkpoint) != 0 {
		t.Fatal("failed page advanced cursor")
	}
	var known int
	h.db.QueryRow(`SELECT count(*) FROM usage_call WHERE tokens IS NOT NULL OR cost IS NOT NULL`).Scan(&known)
	if known != 0 {
		t.Fatal("missing usage fabricated")
	}
}

func TestSessionExpiryAndLoginLimit(t *testing.T) {
	h, _, _ := setup(t)
	if _, err := h.db.Exec(`UPDATE auth_session SET last_seen_at=now()-interval '13 hours'`); err != nil {
		t.Fatal(err)
	}
	h.call("GET", "/topics", nil, 401)
	for i := 0; i < 9; i++ {
		h.call("POST", "/session", map[string]string{"password": "incorrect password"}, 401)
	}
	h.call("POST", "/session", map[string]string{"password": "incorrect password"}, 429)
}
