package app_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"info-radar/internal/jobs"
	"net/http"
	"strings"
	"testing"
	"time"
)

func executeAll(t *testing.T, w *jobs.Worker) int {
	t.Helper()
	count := 0
	for {
		r, err := w.Claim(context.Background())
		if err == sql.ErrNoRows {
			return count
		}
		if err != nil {
			t.Fatal(err)
		}
		w.Execute(context.Background(), r)
		count++
		if count > 100 {
			t.Fatal("too many runs")
		}
	}
}

func rssItemAt(guid, link, title, desc string, published time.Time) string {
	return fmt.Sprintf(`<item><guid>%s</guid><link>%s</link><title>%s</title><description>%s</description><pubDate>%s</pubDate></item>`,
		guid, link, title, desc, published.Format(time.RFC3339))
}

func seedSource(t *testing.T, h *harness, topicID, url string) string {
	t.Helper()
	var id string
	if err := h.db.QueryRow(`INSERT INTO source(connector,canonical_url,scope_key) VALUES('rss',$1,'') ON CONFLICT(connector,canonical_url,scope_key) DO UPDATE SET canonical_url=excluded.canonical_url RETURNING id`, url).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.Exec(`INSERT INTO topic_source(topic_id,source_id,initial_days,initialized,last_success_at) VALUES($1,$2,0,true,now()) ON CONFLICT(topic_id,source_id) DO UPDATE SET last_success_at=now()`, topicID, id); err != nil {
		t.Fatal(err)
	}
	return id
}

func seedRun(t *testing.T, h *harness, topicID string) string {
	t.Helper()
	var id string
	if err := h.db.QueryRow(`INSERT INTO run(topic_id,kind,status,finished_at) VALUES(NULLIF($1,'')::uuid,'subscription','succeeded',now()) RETURNING id`, topicID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func seedArticle(t *testing.T, h *harness, topicID, sourceID, runID, title string, score, importance, quality float64) string {
	t.Helper()
	analysis, _ := json.Marshal(map[string]any{
		"title_zh": "中文-" + title, "summary_zh": "摘要 " + title, "labels": []string{"Paper"},
		"importance": importance, "quality": quality, "reason": "测试依据", "evidence": []int{1}, "basis": "abstract",
	})
	scores, _ := json.Marshal(map[string]any{
		"relevance": 90.0, "interest": 80.0, "importance": importance, "quality": quality, "novelty": 80.0, "freshness": 80.0,
	})
	slug := strings.ReplaceAll(title, " ", "-")
	url := "https://example.org/" + slug
	var id string
	err := h.db.QueryRow(`INSERT INTO article(canonical_url,title_original,title_zh,summary_zh,published_at,first_seen_at,fingerprint,analysis)
		VALUES($1,$2,$3,$4,now(),now(),$5,$6)
		ON CONFLICT(canonical_url) DO UPDATE SET canonical_url=excluded.canonical_url RETURNING id`,
		url, title, "中文-"+title, "摘要 "+title, "fp-"+title, string(analysis)).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.Exec(`INSERT INTO topic_article(topic_id,article_id,first_ready_at,origin,rank_score,explanation,visibility,scores,score_version)
		VALUES($1,$2,now(),'subscription',$3,'测试','visible',$4,'test') ON CONFLICT(topic_id,article_id) DO NOTHING`,
		topicID, id, score, string(scores)); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.Exec(`INSERT INTO occurrence(article_id,source_id,external_key,original_url,run_id) VALUES($1,$2,$3,$4,$5)
		ON CONFLICT(source_id,external_key) DO NOTHING`, id, sourceID, sourceID+"-"+title, url, runID); err != nil {
		t.Fatal(err)
	}
	return id
}

func editionByWindow(t *testing.T, h *harness, scope, kind, topicID string, start, end time.Time) map[string]any {
	t.Helper()
	path := "/editions?scope=" + scope + "&kind=" + kind
	if topicID != "" {
		path += "&topic_id=" + topicID
	}
	out := h.call("GET", path, nil, 200)
	for _, raw := range out["items"].([]any) {
		item := raw.(map[string]any)
		st, _ := time.Parse(time.RFC3339Nano, item["window_start"].(string))
		en, _ := time.Parse(time.RFC3339Nano, item["window_end"].(string))
		if st.Equal(start) && en.Equal(end) {
			return item
		}
	}
	return nil
}

func TestM4BackfillWindowAndTopicEditions(t *testing.T) {
	h, w, _ := setup(t)
	tz, _ := time.LoadLocation("Asia/Shanghai")
	nowLocal := time.Now().In(tz)
	dayStart := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, tz)
	dayEnd := dayStart.AddDate(0, 0, 1)
	oldStart := dayStart.AddDate(0, 0, -1)
	feed := feedXML(
		rssItemAt("start", "https://example.org/start", "Boundary Start Paper", "Boundary start evidence.", dayStart),
		rssItemAt("old", "https://example.org/old", "Old Day Paper", "Old day evidence.", dayStart.Add(-12*time.Hour)),
		rssItemAt("end", "https://example.org/end", "Boundary End Paper", "Boundary end evidence.", dayEnd),
	)
	setTransport(h.s, w, func(r *http.Request) (*http.Response, error) {
		return httpResponse(200, feed), nil
	})
	topic := h.call("POST", "/topics", map[string]string{"name": "Delivery Window"}, 201)
	topicID := topic["id"].(string)
	subscribeFeed(h, topicID, "https://example.org/feed", 30)
	execute(t, w)
	feedOut := h.call("GET", "/feed?topic_id="+topicID+"&limit=100", nil, 200)
	if feedOut["total"].(float64) != 3 {
		t.Fatalf("feed total=%v", feedOut["total"])
	}

	run := h.call("POST", "/runs", map[string]any{
		"kind": "top10", "topic_id": topicID,
		"range": map[string]any{"start": dayStart, "end": dayEnd},
	}, 202)
	execute(t, w)
	runDetail := h.call("GET", "/runs/"+run["run_id"].(string), nil, 200)
	if runDetail["status"] != "succeeded" {
		t.Fatalf("top10 run=%#v", runDetail)
	}
	edition := editionByWindow(t, h, "topic", "top10", topicID, dayStart, dayEnd)
	if edition == nil || edition["current_version"].(float64) != 1 || edition["status"] != "published" {
		t.Fatalf("today edition=%#v", edition)
	}
	detail := h.call("GET", "/editions/"+edition["id"].(string)+"/versions/1", nil, 200)
	items := detail["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["current_title_original"] != "Boundary Start Paper" {
		t.Fatalf("today items=%#v", items)
	}
	if detail["versions_count"].(float64) != 1 {
		t.Fatalf("versions_count=%v", detail["versions_count"])
	}
	versions := h.call("GET", "/editions/"+edition["id"].(string)+"/versions", nil, 200)
	if len(versions["items"].([]any)) != 1 {
		t.Fatalf("versions=%#v", versions)
	}

	runOld := h.call("POST", "/runs", map[string]any{
		"kind": "top10", "topic_id": topicID,
		"range": map[string]any{"start": oldStart, "end": dayStart},
	}, 202)
	execute(t, w)
	_ = runOld
	oldEdition := editionByWindow(t, h, "topic", "top10", topicID, oldStart, dayStart)
	if oldEdition == nil {
		t.Fatal("old window edition missing")
	}
	oldDetail := h.call("GET", "/editions/"+oldEdition["id"].(string)+"/versions/1", nil, 200)
	oldItems := oldDetail["items"].([]any)
	if len(oldItems) != 1 || oldItems[0].(map[string]any)["current_title_original"] != "Old Day Paper" {
		t.Fatalf("old items=%#v", oldItems)
	}
}

func TestM4GlobalTop10BriefHomeAndSchedules(t *testing.T) {
	h, w, fake := setup(t)
	tz, _ := time.LoadLocation("Asia/Shanghai")
	nowLocal := time.Now().In(tz)
	dayStart := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, tz)
	dayEnd := dayStart.AddDate(0, 0, 1)

	topicA := h.call("POST", "/topics", map[string]string{"name": "Global A"}, 201)
	topicB := h.call("POST", "/topics", map[string]string{"name": "Global B"}, 201)
	topicC := h.call("POST", "/topics", map[string]string{"name": "Empty Brief"}, 201)
	idA, idB, idC := topicA["id"].(string), topicB["id"].(string), topicC["id"].(string)
	srcA := seedSource(t, h, idA, "https://example.org/source-a")
	srcB := seedSource(t, h, idB, "https://example.org/source-b")
	srcC := seedSource(t, h, idC, "https://example.org/source-c")
	runA := seedRun(t, h, idA)
	runB := seedRun(t, h, idB)
	runC := seedRun(t, h, idC)
	for i := 0; i < 4; i++ {
		seedArticle(t, h, idA, srcA, runA, fmt.Sprintf("Alpha Paper %d", i), 95-float64(i), 70-float64(i), 80)
	}
	for i := 0; i < 3; i++ {
		seedArticle(t, h, idB, srcB, runB, fmt.Sprintf("Beta Paper %d", i), 93-float64(i), 90-float64(i), 80)
	}
	seedArticle(t, h, idA, srcA, runA, "Shared Paper", 99, 85, 90)
	seedArticle(t, h, idB, srcB, runB, "Shared Paper", 99, 85, 90)

	runTop := h.call("POST", "/runs", map[string]any{
		"kind": "top10", "range": map[string]any{"start": dayStart, "end": dayEnd},
	}, 202)
	execute(t, w)
	if out := h.call("GET", "/runs/"+runTop["run_id"].(string), nil, 200); out["status"] != "succeeded" {
		t.Fatalf("global top10 run=%#v", out)
	}
	topEdition := editionByWindow(t, h, "global", "top10", "", dayStart, dayEnd)
	if topEdition == nil {
		t.Fatal("global top10 edition missing")
	}
	topDetail := h.call("GET", "/editions/"+topEdition["id"].(string)+"/versions/1", nil, 200)
	topItems := topDetail["items"].([]any)
	if len(topItems) != 8 {
		t.Fatalf("global top10 items=%d want=8", len(topItems))
	}
	seen := map[string]bool{}
	topicSeen := map[string]bool{}
	for _, raw := range topItems {
		item := raw.(map[string]any)
		id := item["article_id"].(string)
		if seen[id] {
			t.Fatalf("duplicate article in global top10: %s", id)
		}
		seen[id] = true
		if tid, ok := item["topic_id"].(string); ok {
			topicSeen[tid] = true
		}
	}
	if !topicSeen[idA] || !topicSeen[idB] {
		t.Fatalf("global top10 topics=%v", topicSeen)
	}

	fake.briefFn = func(input any) string {
		m := input.(map[string]any)
		articles := m["articles"].([]any)
		first := articles[0].(map[string]any)["id"].(string)
		if len(articles) == 1 {
			return fmt.Sprintf(`{"summary":"本期综合简报","claims":[{"text":"有效结论","article_ids":[%q]}]}`, first)
		}
		second := articles[1].(map[string]any)["id"].(string)
		return fmt.Sprintf(`{"summary":"本期综合简报","claims":[{"text":"有效结论","article_ids":[%q]},{"text":"无效引用","article_ids":["NOPE"]},{"text":"多引用结论","article_ids":[%q,%q]}]}`, first, first, second)
	}
	runBrief := h.call("POST", "/runs", map[string]any{
		"kind": "brief", "range": map[string]any{"start": dayStart, "end": dayEnd},
	}, 202)
	execute(t, w)
	if out := h.call("GET", "/runs/"+runBrief["run_id"].(string), nil, 200); out["status"] != "succeeded" {
		t.Fatalf("global brief run=%#v", out)
	}
	briefEdition := editionByWindow(t, h, "global", "brief", "", dayStart, dayEnd)
	if briefEdition == nil {
		t.Fatal("global brief edition missing")
	}
	briefDetail := h.call("GET", "/editions/"+briefEdition["id"].(string)+"/versions/1", nil, 200)
	version := briefDetail["version"].(map[string]any)
	body := version["body"].(map[string]any)
	if body["summary"] != "本期综合简报" {
		t.Fatalf("brief body=%#v", body)
	}
	claims := body["claims"].([]any)
	if len(claims) != 2 || body["rejected_claims"].(float64) != 1 {
		t.Fatalf("claims=%#v rejected=%v", claims, body["rejected_claims"])
	}
	briefItems := briefDetail["items"].([]any)
	if len(briefItems) != 8 {
		t.Fatalf("brief items=%d want=8", len(briefItems))
	}
	itemIDs := map[string]bool{}
	keys := map[string]bool{}
	for _, raw := range briefItems {
		item := raw.(map[string]any)
		itemIDs[item["article_id"].(string)] = true
		keys[item["citation_key"].(string)] = true
	}
	for _, raw := range claims {
		claim := raw.(map[string]any)
		for _, id := range claim["article_ids"].([]any) {
			if !itemIDs[id.(string)] {
				t.Fatalf("claim references missing item %v", id)
			}
		}
		for _, key := range claim["citation_keys"].([]any) {
			if !keys[key.(string)] {
				t.Fatalf("claim references missing citation %v", key)
			}
		}
	}

	beforeCalls := fake.calls
	runEmpty := h.call("POST", "/runs", map[string]any{
		"kind": "brief", "topic_id": idC,
		"range": map[string]any{"start": dayStart, "end": dayEnd},
	}, 202)
	execute(t, w)
	emptyEdition := editionByWindow(t, h, "topic", "brief", idC, dayStart, dayEnd)
	if emptyEdition == nil || emptyEdition["current_version"].(float64) != 1 {
		t.Fatalf("empty brief edition=%#v", emptyEdition)
	}
	emptyDetail := h.call("GET", "/editions/"+emptyEdition["id"].(string)+"/versions/1", nil, 200)
	emptyBody := emptyDetail["version"].(map[string]any)["body"].(map[string]any)
	if emptyBody["generation_status"] != "skipped_empty" || len(emptyBody["claims"].([]any)) != 0 || len(emptyDetail["items"].([]any)) != 0 {
		t.Fatalf("empty brief=%#v", emptyDetail)
	}
	if fake.calls != beforeCalls {
		t.Fatalf("empty brief called model: before=%d after=%d", beforeCalls, fake.calls)
	}
	_ = runEmpty
	seedArticle(t, h, idC, srcC, runC, "Recovered Paper", 90, 85, 80)
	reissue := h.call("POST", "/runs", map[string]any{
		"kind": "brief", "topic_id": idC,
		"range": map[string]any{"start": dayStart, "end": dayEnd},
	}, 202)
	execute(t, w)
	reissueRun := h.call("GET", "/runs/"+reissue["run_id"].(string), nil, 200)
	result := reissueRun["result"].(map[string]any)
	if result["version"].(float64) != 2 || result["reused"] != false {
		t.Fatalf("empty brief recovery result=%#v", result)
	}
	recovered := h.call("GET", "/editions/"+emptyEdition["id"].(string)+"/versions/2", nil, 200)
	recoveredBody := recovered["version"].(map[string]any)["body"].(map[string]any)
	if len(recoveredBody["claims"].([]any)) != 1 || len(recovered["items"].([]any)) != 1 {
		t.Fatalf("recovered brief=%#v", recovered)
	}
	original := h.call("GET", "/editions/"+emptyEdition["id"].(string)+"/versions/1", nil, 200)
	if len(original["items"].([]any)) != 0 {
		t.Fatalf("original brief overwritten: %#v", original)
	}

	home := h.call("GET", "/home", nil, 200)
	today := home["today"].(map[string]any)
	if today["new_articles"].(float64) < 9 {
		t.Fatalf("home today=%#v", today)
	}
	if len(home["topics"].([]any)) != 3 || home["top10"] == nil || home["brief"] == nil {
		t.Fatalf("home=%#v", home)
	}
	if _, ok := home["coverage"].(map[string]any); !ok {
		t.Fatalf("home coverage missing: %#v", home["coverage"])
	}

	schedules := h.call("GET", "/schedules", nil, 200)
	globalKinds := map[string]bool{}
	for _, raw := range schedules["items"].([]any) {
		sc := raw.(map[string]any)
		if sc["topic_id"] == nil {
			globalKinds[sc["kind"].(string)] = true
		}
	}
	if !globalKinds["top10"] || !globalKinds["brief"] {
		t.Fatalf("global schedules=%v", globalKinds)
	}
	if _, err := h.db.Exec(`UPDATE schedule SET next_run_at=now()-interval '1 second' WHERE scope='global' AND kind='top10'`); err != nil {
		t.Fatal(err)
	}
	if err := w.Schedule(context.Background()); err != nil {
		t.Fatal(err)
	}
	var globalRuns int
	if err := h.db.QueryRow(`SELECT count(*) FROM run WHERE kind='top10' AND topic_id IS NULL`).Scan(&globalRuns); err != nil || globalRuns == 0 {
		t.Fatalf("global schedule did not create run: %d err=%v", globalRuns, err)
	}
	executeAll(t, w)
}

func TestM4PartialPublishAndSupplement(t *testing.T) {
	h, w, _ := setup(t)
	item0 := rssItemAt("f1-0", "https://example.org/f1-0", "Baseline One", "Baseline one.", time.Now().Add(-time.Hour))
	item0b := rssItemAt("f2-0", "https://example.org/f2-0", "Baseline Two", "Baseline two.", time.Now().Add(-time.Hour))
	item1 := rssItemAt("f1-1", "https://example.org/item1", "Initial Important Paper", "Initial evidence.", time.Now())
	item2 := rssItemAt("f2-2", "https://example.org/item2", "Late Important Paper", "Late evidence.", time.Now())
	dupItem := rssItemAt("f2-dup", "https://example.org/item1", "Initial Important Paper", "Duplicate evidence.", time.Now())
	feed1Body, feed2Body := feedXML(item0), feedXML(item0b)
	failSecond := false
	setTransport(h.s, w, func(r *http.Request) (*http.Response, error) {
		switch r.URL.String() {
		case "https://example.org/feed1":
			return httpResponse(200, feed1Body), nil
		case "https://example.org/feed2":
			if failSecond {
				return httpResponse(500, "temporary failure"), nil
			}
			return httpResponse(200, feed2Body), nil
		default:
			t.Fatalf("unexpected request %s", r.URL.String())
			return nil, nil
		}
	})
	topic := h.call("POST", "/topics", map[string]string{"name": "Partial Delivery"}, 201)
	topicID := topic["id"].(string)
	subscribeFeed(h, topicID, "https://example.org/feed1", 0)
	subscribeFeed(h, topicID, "https://example.org/feed2", 0)
	executeAll(t, w)
	var articles int
	h.db.QueryRow(`SELECT count(*) FROM article`).Scan(&articles)
	if articles != 0 {
		t.Fatalf("baseline ingested articles: %d", articles)
	}

	feed1Body = feedXML(item1)
	failSecond = true
	windowStart := time.Now().Add(-time.Minute).Truncate(time.Microsecond)
	initialRun := h.call("POST", "/runs", map[string]string{"kind": "subscription", "topic_id": topicID}, 202)
	execute(t, w)
	windowEnd := time.Now().Add(time.Millisecond).Truncate(time.Microsecond)
	initialDetail := h.call("GET", "/runs/"+initialRun["run_id"].(string), nil, 200)
	if initialDetail["status"] != "queued" {
		t.Fatalf("partial collection should be queued for retry: %#v", initialDetail)
	}
	runTopV1 := h.call("POST", "/runs", map[string]any{
		"kind": "top10", "topic_id": topicID,
		"range": map[string]any{"start": windowStart, "end": windowEnd},
	}, 202)
	execute(t, w)
	v1Edition := editionByWindow(t, h, "topic", "top10", topicID, windowStart, windowEnd)
	if v1Edition == nil || v1Edition["current_version"].(float64) != 1 || v1Edition["status"] != "partial" {
		t.Fatalf("v1 edition=%#v", v1Edition)
	}
	v1 := h.call("GET", "/editions/"+v1Edition["id"].(string)+"/versions/1", nil, 200)
	if len(v1["items"].([]any)) != 1 {
		t.Fatalf("v1 items=%#v", v1["items"])
	}
	v1Coverage := v1["version"].(map[string]any)["coverage"].(map[string]any)
	if v1Coverage["failed_sources"].(float64) != 1 || v1Coverage["total_sources"].(float64) != 2 {
		t.Fatalf("v1 coverage=%#v", v1Coverage)
	}
	_ = runTopV1

	feed2Body = feedXML(item2, dupItem)
	failSecond = false
	time.Sleep(2 * time.Millisecond)
	if _, err := h.db.Exec(`UPDATE run SET available_at=now() WHERE id=$1`, initialRun["run_id"]); err != nil {
		t.Fatal(err)
	}
	execute(t, w)
	retried := h.call("GET", "/runs/"+initialRun["run_id"].(string), nil, 200)
	if retried["status"] != "succeeded" {
		t.Fatalf("retry run=%#v", retried)
	}
	h.db.QueryRow(`SELECT count(*) FROM article`).Scan(&articles)
	if articles != 2 {
		t.Fatalf("articles after retry=%d want=2", articles)
	}

	reissue := h.call("POST", "/runs", map[string]any{
		"kind": "top10", "topic_id": topicID,
		"range": map[string]any{"start": windowStart, "end": windowEnd},
	}, 202)
	execute(t, w)
	reissueRun := h.call("GET", "/runs/"+reissue["run_id"].(string), nil, 200)
	reissueResult := reissueRun["result"].(map[string]any)
	if reissueResult["version"].(float64) != 2 || reissueResult["reused"] != false || reissueResult["status"] != "published" {
		t.Fatalf("reissue result=%#v", reissueResult)
	}
	versions := h.call("GET", "/editions/"+v1Edition["id"].(string)+"/versions", nil, 200)
	if len(versions["items"].([]any)) != 2 {
		t.Fatalf("versions after reissue=%#v", versions)
	}
	v2 := h.call("GET", "/editions/"+v1Edition["id"].(string)+"/versions/2", nil, 200)
	if len(v2["items"].([]any)) != 2 {
		t.Fatalf("v2 items=%#v", v2["items"])
	}
	diff := v2["diff"].(map[string]any)
	if len(diff["added_items"].([]any)) != 1 {
		t.Fatalf("v2 diff=%#v", diff)
	}
	v1Again := h.call("GET", "/editions/"+v1Edition["id"].(string)+"/versions/1", nil, 200)
	if len(v1Again["items"].([]any)) != 1 {
		t.Fatalf("v1 overwritten: %#v", v1Again)
	}

	again := h.call("POST", "/runs", map[string]any{
		"kind": "top10", "topic_id": topicID,
		"range": map[string]any{"start": windowStart, "end": windowEnd},
	}, 202)
	execute(t, w)
	againRun := h.call("GET", "/runs/"+again["run_id"].(string), nil, 200)
	againResult := againRun["result"].(map[string]any)
	if againResult["version"].(float64) != 2 || againResult["reused"] != true {
		t.Fatalf("idempotent reissue result=%#v", againResult)
	}
	versions = h.call("GET", "/editions/"+v1Edition["id"].(string)+"/versions", nil, 200)
	if len(versions["items"].([]any)) != 2 {
		t.Fatalf("reissue created duplicate version: %#v", versions)
	}

	nextStart := windowEnd
	nextEnd := windowEnd.Add(time.Hour)
	nextRun := h.call("POST", "/runs", map[string]any{
		"kind": "top10", "topic_id": topicID,
		"range": map[string]any{"start": nextStart, "end": nextEnd},
	}, 202)
	execute(t, w)
	_ = nextRun
	nextEdition := editionByWindow(t, h, "topic", "top10", topicID, nextStart, nextEnd)
	if nextEdition == nil {
		t.Fatal("next window edition missing")
	}
	nextDetail := h.call("GET", "/editions/"+nextEdition["id"].(string)+"/versions/1", nil, 200)
	if len(nextDetail["items"].([]any)) != 0 {
		t.Fatalf("late article duplicated into next period: %#v", nextDetail["items"])
	}
}
