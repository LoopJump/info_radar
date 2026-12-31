package app_test

import (
	"fmt"
	"math"
	"net/http"
	"strings"
	"testing"
)

func feedXML(items ...string) string {
	return `<rss><channel>` + strings.Join(items, "") + `</channel></rss>`
}

func rssItem(guid, link, title, desc string) string {
	return fmt.Sprintf(`<item><guid>%s</guid><link>%s</link><title>%s</title><description>%s</description></item>`, guid, link, title, desc)
}

func subscribeFeed(h *harness, topicID, url string, days int) map[string]any {
	preview := h.call("POST", "/sources/preview", map[string]string{"url": url}, 200)
	return h.call("POST", "/topics/"+topicID+"/subscriptions", map[string]any{"preview_id": preview["preview_id"], "initial_days": days}, 201)
}

func findCard(items []any, title string) map[string]any {
	for _, raw := range items {
		card := raw.(map[string]any)
		if card["title_original"] == title {
			return card
		}
	}
	return nil
}

func approx(v, want, delta float64) bool { return math.Abs(v-want) <= delta }

func TestM3EventDedupeAndIndependentViewpoints(t *testing.T) {
	h, w, fake := setup(t)
	feed1 := feedXML(
		rssItem("official", "https://example.org/official", "PostgreSQL 18 Release Announcement", "Official release evidence."),
		rssItem("review", "https://example.org/review", "PostgreSQL 18 Release Independent Review", "Independent review evidence."),
	)
	feed2 := feedXML(
		rssItem("repost", "https://example.org/repost", "PostgreSQL 18 Release Announcement", "Repost of the official announcement."),
	)
	setTransport(h.s, w, func(r *http.Request) (*http.Response, error) {
		switch r.URL.String() {
		case "https://example.org/feed1":
			return httpResponse(200, feed1), nil
		case "https://example.org/feed2":
			return httpResponse(200, feed2), nil
		default:
			t.Fatalf("unexpected request %s", r.URL.String())
			return nil, nil
		}
	})
	eventCalls := 0
	fake.eventFn = func(input any) string {
		m := input.(map[string]any)
		candidates := m["candidates"].([]any)
		id := candidates[0].(map[string]any)["id"].(string)
		eventCalls++
		if eventCalls == 1 {
			return fmt.Sprintf(`{"relation":"independent","candidate_id":"%s","delta":"独立评测，提供独立实验数据"}`, id)
		}
		return fmt.Sprintf(`{"relation":"duplicate","candidate_id":"%s","delta":"转载官方公告"}`, id)
	}
	topic := h.call("POST", "/topics", map[string]string{"name": "Events"}, 201)
	topicID := topic["id"].(string)
	subscribeFeed(h, topicID, "https://example.org/feed1", 30)
	execute(t, w)
	subscribeFeed(h, topicID, "https://example.org/feed2", 30)
	execute(t, w)
	feed := h.call("GET", "/feed?limit=100", nil, 200)
	if feed["total"].(float64) != 2 {
		t.Fatalf("feed should fold duplicate: %#v", feed)
	}
	items := feed["items"].([]any)
	official := findCard(items, "PostgreSQL 18 Release Announcement")
	review := findCard(items, "PostgreSQL 18 Release Independent Review")
	if official == nil || review == nil {
		t.Fatalf("missing event cards: %#v", items)
	}
	if official["event_role"] != "primary" || review["event_role"] != "independent" {
		t.Fatalf("roles official=%v review=%v", official["event_role"], review["event_role"])
	}
	if official["event_id"] == nil || official["event_id"] != review["event_id"] {
		t.Fatalf("independent review not linked to event: %v %v", official["event_id"], review["event_id"])
	}
	if len(official["sources"].([]any)) != 2 {
		t.Fatalf("duplicate source not folded into announcement: %#v", official["sources"])
	}
	if len(official["related"].([]any)) != 1 {
		t.Fatalf("related articles missing: %#v", official["related"])
	}
	searchOut := h.call("GET", "/search?limit=100", nil, 200)
	if searchOut["total"].(float64) != 2 {
		t.Fatalf("search showed duplicate: %#v", searchOut)
	}
	var articles, events, duplicates int
	h.db.QueryRow(`SELECT count(*) FROM article`).Scan(&articles)
	h.db.QueryRow(`SELECT count(*) FROM event`).Scan(&events)
	h.db.QueryRow(`SELECT count(*) FROM event_article WHERE role='duplicate'`).Scan(&duplicates)
	if articles != 3 || events != 1 || duplicates != 1 {
		t.Fatalf("articles=%d events=%d duplicates=%d", articles, events, duplicates)
	}
	var merged string
	if err := h.db.QueryRow(`SELECT merged_into::text FROM article WHERE canonical_url='https://example.org/repost'`).Scan(&merged); err != nil || merged == "" {
		t.Fatalf("duplicate not merged: %s err=%v", merged, err)
	}
}

func TestM3CrossTopicScoresSharedReadingAndRescore(t *testing.T) {
	h, w, fake := setup(t)
	feed := feedXML(rssItem("single", "https://example.org/single", "Storage Engine Paper", "Paper evidence."))
	setTransport(h.s, w, func(r *http.Request) (*http.Response, error) {
		return httpResponse(200, feed), nil
	})
	fake.relevanceScores = []float64{90, 40}
	topic1 := h.call("POST", "/topics", map[string]any{
		"name": "Strict Relevance", "weights": map[string]float64{"relevance": 100, "interest": 0, "importance": 0, "quality": 0, "novelty": 0, "freshness": 0},
	}, 201)
	topic2 := h.call("POST", "/topics", map[string]string{"name": "Default Weights"}, 201)
	id1, id2 := topic1["id"].(string), topic2["id"].(string)
	preview := h.call("POST", "/sources/preview", map[string]string{"url": "https://example.org/rss"}, 200)
	h.call("POST", "/topics/"+id1+"/subscriptions", map[string]any{"preview_id": preview["preview_id"], "initial_days": 30}, 201)
	execute(t, w)
	h.call("POST", "/topics/"+id2+"/subscriptions", map[string]any{"preview_id": preview["preview_id"], "initial_days": 30}, 201)
	execute(t, w)
	feed1 := h.call("GET", "/feed?topic_id="+id1, nil, 200)
	feed2 := h.call("GET", "/feed?topic_id="+id2, nil, 200)
	card1 := feed1["items"].([]any)[0].(map[string]any)
	card2 := feed2["items"].([]any)[0].(map[string]any)
	if card1["article_id"] != card2["article_id"] {
		t.Fatal("same article not shared across topics")
	}
	score1, score2 := card1["score"].(float64), card2["score"].(float64)
	if !approx(score1, 90, 0.001) || !approx(score2, 3850.0/60.0, 0.01) || score1 == score2 {
		t.Fatalf("scores not topic specific: topic1=%v topic2=%v", score1, score2)
	}
	detail1 := card1["score_detail"].(map[string]any)
	detail2 := card2["score_detail"].(map[string]any)
	if detail1["weight_version"] == detail2["weight_version"] || card1["score_topic_id"] != id1 || card2["score_topic_id"] != id2 {
		t.Fatalf("score ownership/version mismatch: %#v %#v", detail1, detail2)
	}
	articleID := card1["article_id"].(string)
	h.call("PATCH", "/articles/"+articleID+"/state", map[string]any{"state": "read", "saved": true}, 200, "If-Match", "0")
	article := h.call("GET", "/articles/"+articleID, nil, 200)
	if article["state"] != "read" || article["saved"] != true {
		t.Fatalf("reading state not shared: %#v", article)
	}
	feed2 = h.call("GET", "/feed?topic_id="+id2, nil, 200)
	shared := feed2["items"].([]any)[0].(map[string]any)
	if shared["state"] != "read" || shared["saved"] != true {
		t.Fatalf("topic2 did not share reading state: %#v", shared)
	}
	var rows int
	h.db.QueryRow(`SELECT count(*) FROM reading_state WHERE article_id=$1`, articleID).Scan(&rows)
	if rows != 1 {
		t.Fatal("reading state duplicated")
	}
	// Changing weights reorders immediately without recrawling.
	callsBefore := fake.calls
	versionBefore := card1["score_version"]
	h.call("PATCH", "/topics/"+id1, map[string]any{
		"weights": map[string]float64{"relevance": 0, "interest": 0, "importance": 100, "quality": 0, "novelty": 0, "freshness": 0},
	}, 200, "If-Match", "1")
	feed1 = h.call("GET", "/feed?topic_id="+id1, nil, 200)
	updated := feed1["items"].([]any)[0].(map[string]any)
	if !approx(updated["score"].(float64), 80, 0.001) || updated["score_version"] == versionBefore {
		t.Fatalf("rescore failed: %#v", updated)
	}
	if fake.calls != callsBefore {
		t.Fatalf("rescore recrawled or called model: %d -> %d", callsBefore, fake.calls)
	}
}

func TestM3FeedbackPreferencesResetAndRollback(t *testing.T) {
	h, w, fake := setup(t)
	topic := h.call("POST", "/topics", map[string]string{"name": "Preferences"}, 201)
	topicID := topic["id"].(string)
	preview := h.call("POST", "/sources/preview", map[string]string{"url": "https://example.org/rss"}, 200)
	h.call("POST", "/topics/"+topicID+"/subscriptions", map[string]any{"preview_id": preview["preview_id"], "initial_days": 30}, 201)
	execute(t, w)
	feed := h.call("GET", "/feed?limit=100", nil, 200)
	items := feed["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("feed %#v", feed)
	}
	cardA := items[0].(map[string]any)
	cardB := items[1].(map[string]any)
	articleA, articleB := cardA["article_id"].(string), cardB["article_id"].(string)
	sourceID := cardA["sources"].([]any)[0].(map[string]any)["id"].(string)

	like := h.call("POST", "/feedback", map[string]any{"article_id": articleA, "action": "like", "reason": "", "client_event_id": "evt-like-1"}, 200)
	likeID := like["id"].(string)
	replay := h.call("POST", "/feedback", map[string]any{"article_id": articleA, "action": "like", "reason": "", "client_event_id": "evt-like-1"}, 200)
	if replay["id"] != likeID {
		t.Fatal("client event replay returned new feedback")
	}
	prefs := h.call("GET", "/preferences", nil, 200)
	learned := prefs["learned"].(map[string]any)
	values := learned["values"].(map[string]any)
	tags := values["tags"].(map[string]any)
	if v, ok := tags["paper"].(float64); !ok || !approx(v, 71.4286, 0.01) {
		t.Fatalf("learned tag preference mismatch: %#v", tags)
	}
	depths := values["depths"].(map[string]any)
	if v, ok := depths["deep"].(float64); !ok || !approx(v, 71.4286, 0.01) {
		t.Fatalf("learned depth preference mismatch: %#v", depths)
	}
	if _, ok := values["sources"].(map[string]any)[sourceID]; !ok {
		t.Fatalf("source preference missing: %#v", values["sources"])
	}

	dislike := h.call("POST", "/feedback", map[string]any{"article_id": articleA, "action": "dislike", "reason": "", "client_event_id": "evt-dislike-1"}, 200)
	if dislike["revoked_id"] != likeID {
		t.Fatalf("opposite vote did not revoke: %#v", dislike)
	}
	dislikeID := dislike["id"].(string)
	detail := h.call("GET", "/articles/"+articleA, nil, 200)
	if len(detail["feedback"].([]any)) != 1 || detail["feedback"].([]any)[0].(map[string]any)["action"] != "dislike" {
		t.Fatalf("active feedback mismatch: %#v", detail["feedback"])
	}
	prefs = h.call("GET", "/preferences", nil, 200)
	tags = prefs["learned"].(map[string]any)["values"].(map[string]any)["tags"].(map[string]any)
	if v := tags["paper"].(float64); !approx(v, 28.5714, 0.01) {
		t.Fatalf("negative preference mismatch: %#v", tags)
	}

	revoked := h.call("POST", "/feedback/"+dislikeID+"/revoke", map[string]any{}, 200)
	revokeID := revoked["id"].(string)
	detail = h.call("GET", "/articles/"+articleA, nil, 200)
	if len(detail["feedback"].([]any)) != 0 {
		t.Fatalf("feedback still active after revoke: %#v", detail["feedback"])
	}
	prefs = h.call("GET", "/preferences", nil, 200)
	if len(prefs["learned"].(map[string]any)["values"].(map[string]any)["tags"].(map[string]any)) != 0 {
		t.Fatal("revoke left learned tags")
	}
	h.call("POST", "/feedback/"+revokeID+"/revoke", map[string]any{}, 422)
	h.call("POST", "/feedback/"+dislikeID+"/revoke", map[string]any{}, 409)

	shallow := h.call("POST", "/feedback", map[string]any{"article_id": articleA, "action": "like", "reason": "too_shallow", "client_event_id": "evt-shallow-1"}, 200)
	prefs = h.call("GET", "/preferences", nil, 200)
	shallowValues := prefs["learned"].(map[string]any)["values"].(map[string]any)
	if len(shallowValues["tags"].(map[string]any)) != 0 {
		t.Fatalf("too_shallow punished tags: %#v", shallowValues)
	}
	if v := shallowValues["depths"].(map[string]any)["deep"].(float64); !approx(v, 71.4286, 0.01) {
		t.Fatalf("too_shallow depth mismatch: %#v", shallowValues)
	}
	h.call("POST", "/feedback/"+shallow["id"].(string)+"/revoke", map[string]any{}, 200)

	callsBefore := fake.calls
	scoreBefore := h.call("GET", "/feed?topic_id="+topicID, nil, 200)["items"].([]any)[0].(map[string]any)["score"].(float64)
	prefs = h.call("GET", "/preferences", nil, 200)
	if prefs["explicit"] != nil {
		t.Fatalf("unexpected initial explicit preference: %#v", prefs["explicit"])
	}
	patched := h.call("PATCH", "/preferences", map[string]any{"values": map[string]any{
		"tags": map[string]float64{"paper": 20}, "types": map[string]float64{"paper": 20},
		"depths": map[string]float64{"deep": 20}, "sources": map[string]float64{sourceID: 20},
	}}, 200, "If-Match", "0")
	if patched["explicit"].(map[string]any)["version"].(float64) != 1 {
		t.Fatalf("explicit version mismatch: %#v", patched["explicit"])
	}
	if patched["layers"].(map[string]any)["tags"] != "global_explicit" {
		t.Fatalf("explicit layer not applied: %#v", patched["layers"])
	}
	scoreAfter := h.call("GET", "/feed?topic_id="+topicID, nil, 200)["items"].([]any)[0].(map[string]any)["score"].(float64)
	if scoreAfter == scoreBefore || fake.calls != callsBefore {
		t.Fatalf("explicit preference did not rescore without recrawl: %v -> %v calls %d -> %d", scoreBefore, scoreAfter, callsBefore, fake.calls)
	}

	h.call("POST", "/feedback", map[string]any{"article_id": articleA, "action": "like", "reason": "", "client_event_id": "evt-like-2"}, 200)
	prefs = h.call("GET", "/preferences", nil, 200)
	firstLearned := prefs["learned"].(map[string]any)
	firstVersion := int(firstLearned["version"].(float64))
	h.call("POST", "/feedback", map[string]any{"article_id": articleB, "action": "like", "reason": "", "client_event_id": "evt-like-3"}, 200)
	prefs = h.call("GET", "/preferences", nil, 200)
	secondLearned := prefs["learned"].(map[string]any)
	if int(secondLearned["version"].(float64)) <= firstVersion {
		t.Fatal("learned version did not advance")
	}
	if v := secondLearned["values"].(map[string]any)["tags"].(map[string]any)["paper"].(float64); !approx(v, 80, 0.01) {
		t.Fatalf("two likes should give 80: %#v", secondLearned["values"])
	}
	rolled := h.call("POST", "/preferences/rollback", map[string]any{"kind": "learned", "version": firstVersion}, 200)
	if v := rolled["learned"].(map[string]any)["values"].(map[string]any)["tags"].(map[string]any)["paper"].(float64); !approx(v, 71.4286, 0.01) {
		t.Fatalf("rollback did not restore version: %#v", rolled["learned"])
	}

	reset := h.call("POST", "/preferences/reset", map[string]any{"kind": "learned"}, 200)
	if len(reset["learned"].(map[string]any)["values"].(map[string]any)["tags"].(map[string]any)) != 0 {
		t.Fatalf("reset did not clear learned layer: %#v", reset["learned"])
	}
	if reset["explicit"].(map[string]any)["version"].(float64) != 1 {
		t.Fatal("reset learned affected explicit layer")
	}
	rebuilt := h.call("POST", "/preferences/rebuild", map[string]any{}, 200)
	if len(rebuilt["learned"].(map[string]any)["values"].(map[string]any)["tags"].(map[string]any)) != 0 {
		t.Fatal("rebuild re-imported pre-reset signals")
	}
	h.call("POST", "/feedback", map[string]any{"article_id": articleA, "action": "like", "reason": "", "client_event_id": "evt-like-after-reset"}, 200)
	prefs = h.call("GET", "/preferences", nil, 200)
	if v := prefs["learned"].(map[string]any)["values"].(map[string]any)["tags"].(map[string]any)["paper"].(float64); !approx(v, 71.4286, 0.01) {
		t.Fatalf("new signal after reset not learned: %#v", prefs["learned"])
	}
	h.call("POST", "/preferences/reset", map[string]any{"kind": "explicit"}, 200)
	prefs = h.call("GET", "/preferences", nil, 200)
	if prefs["explicit"].(map[string]any)["values"].(map[string]any)["tags"].(map[string]any) != nil && len(prefs["explicit"].(map[string]any)["values"].(map[string]any)["tags"].(map[string]any)) != 0 {
		t.Fatal("explicit reset kept values")
	}
	if prefs["layers"].(map[string]any)["tags"] != "global_learned" {
		t.Fatalf("explicit reset did not fall back to learned: %#v", prefs["layers"])
	}
}

func TestM3DeepAnalysisReuseAndUnavailable(t *testing.T) {
	h, w, fake := setup(t)
	articleHTML := `<html><head><title>Database Paper</title></head><body><article><h1>Database Paper</h1><p>This paper presents a storage engine method with experiments, evidence and limitations.</p></article></body></html>`
	failArticle := false
	feed := feedXML(rssItem("paper-1", "https://example.org/paper1?utm_source=rss", "Database Paper", "Paper evidence."))
	setTransport(h.s, w, func(r *http.Request) (*http.Response, error) {
		switch r.URL.String() {
		case "https://example.org/rss":
			return httpResponse(200, feed), nil
		case "https://example.org/paper1":
			if failArticle {
				return httpResponse(503, ""), nil
			}
			return httpResponse(200, articleHTML), nil
		default:
			t.Fatalf("unexpected request %s", r.URL.String())
			return nil, nil
		}
	})
	topic := h.call("POST", "/topics", map[string]string{"name": "Deep"}, 201)
	topicID := topic["id"].(string)
	preview := h.call("POST", "/sources/preview", map[string]string{"url": "https://example.org/rss"}, 200)
	h.call("POST", "/topics/"+topicID+"/subscriptions", map[string]any{"preview_id": preview["preview_id"], "initial_days": 30}, 201)
	execute(t, w)
	card := h.call("GET", "/feed", nil, 200)["items"].([]any)[0].(map[string]any)
	articleID := card["article_id"].(string)
	callsBefore := fake.calls
	run := h.call("POST", "/articles/"+articleID+"/analysis", map[string]any{"topic_id": topicID}, 202)
	execute(t, w)
	detail := h.call("GET", "/runs/"+run["run_id"].(string), nil, 200)
	if detail["status"] != "succeeded" {
		t.Fatalf("deep analysis run %#v", detail)
	}
	if fake.calls != callsBefore+1 {
		t.Fatalf("deep analysis calls=%d want=%d", fake.calls, callsBefore+1)
	}
	article := h.call("GET", "/articles/"+articleID, nil, 200)
	deep := article["deep_analysis"].(map[string]any)
	if deep["status"] != "succeeded" || deep["result"].(map[string]any)["background"] != "问题背景" {
		t.Fatalf("deep analysis result %#v", deep)
	}
	prefs := h.call("GET", "/preferences?topic_id="+topicID, nil, 200)
	if v := prefs["learned"].(map[string]any)["values"].(map[string]any)["tags"].(map[string]any)["paper"].(float64); !approx(v, 60, 0.01) {
		t.Fatalf("deep analysis request should add interest signal: %#v", prefs["learned"])
	}
	run2 := h.call("POST", "/articles/"+articleID+"/analysis", map[string]any{"topic_id": topicID}, 202)
	execute(t, w)
	detail2 := h.call("GET", "/runs/"+run2["run_id"].(string), nil, 200)
	if detail2["status"] != "succeeded" || detail2["result"].(map[string]any)["reused"] != true {
		t.Fatalf("cache reuse failed: %#v", detail2)
	}
	if fake.calls != callsBefore+1 {
		t.Fatalf("cached deep analysis called model again: %d", fake.calls)
	}
	failArticle = true
	run3 := h.call("POST", "/articles/"+articleID+"/analysis", map[string]any{"topic_id": topicID}, 202)
	execute(t, w)
	detail3 := h.call("GET", "/runs/"+run3["run_id"].(string), nil, 200)
	if detail3["status"] != "succeeded" || !strings.Contains(fmt.Sprint(detail3["result"].(map[string]any)["limitation"]), "原文暂时不可用") {
		t.Fatalf("unavailable original should preserve result with limitation: %#v", detail3)
	}
	article = h.call("GET", "/articles/"+articleID, nil, 200)
	if !strings.Contains(fmt.Sprint(article["deep_analysis"].(map[string]any)["limitation"]), "原文暂时不可用") {
		t.Fatalf("limitation not exposed: %#v", article["deep_analysis"])
	}
	if fake.calls != callsBefore+1 {
		t.Fatal("unavailable original triggered model call")
	}
}

func TestM3SearchChineseEnglishAndFeedbackFilters(t *testing.T) {
	h, w, _ := setup(t)
	topic := h.call("POST", "/topics", map[string]string{"name": "Search M3"}, 201)
	topicID := topic["id"].(string)
	preview := h.call("POST", "/sources/preview", map[string]string{"url": "https://example.org/rss"}, 200)
	h.call("POST", "/topics/"+topicID+"/subscriptions", map[string]any{"preview_id": preview["preview_id"], "initial_days": 30}, 201)
	execute(t, w)
	items := h.call("GET", "/feed?limit=100", nil, 200)["items"].([]any)
	first := findCard(items, "Database Paper")
	second := findCard(items, "Another Database Paper")
	if first == nil || second == nil {
		t.Fatalf("missing seeded cards: %#v", items)
	}
	firstID, secondID := first["article_id"].(string), second["article_id"].(string)
	h.call("POST", "/feedback", map[string]any{"article_id": firstID, "action": "like", "reason": ""}, 200)
	h.call("POST", "/feedback", map[string]any{"article_id": secondID, "action": "dislike", "reason": "irrelevant"}, 200)
	checks := []struct {
		path  string
		total float64
	}{
		{"/search?q=ANOTHER", 1},
		{"/search?q=研究", 2},
		{"/search?liked=true", 1},
		{"/search?disliked=true", 1},
		{"/search?liked=true&q=database", 1},
		{"/search?disliked=true&q=another", 1},
		{"/search?liked=true&disliked=true", 0},
	}
	for _, c := range checks {
		out := h.call("GET", c.path, nil, 200)
		if out["total"].(float64) != c.total {
			t.Fatalf("%s => %#v", c.path, out)
		}
	}
	article := h.call("GET", "/articles/"+firstID, nil, 200)
	feedbackID := article["feedback"].([]any)[0].(map[string]any)["id"].(string)
	h.call("POST", "/feedback/"+feedbackID+"/revoke", map[string]any{}, 200)
	if out := h.call("GET", "/search?liked=true", nil, 200); out["total"].(float64) != 0 {
		t.Fatalf("revoked feedback still filters: %#v", out)
	}
	h.call("POST", "/feedback", map[string]any{"article_id": firstID, "action": "like", "reason": "bad"}, 422)
	other := h.call("POST", "/topics", map[string]string{"name": "Other Topic"}, 201)
	h.call("POST", "/feedback", map[string]any{"article_id": firstID, "action": "like", "topic_id": other["id"].(string)}, 422)
}

func TestM3ExplorationSlots(t *testing.T) {
	h, w, _ := setup(t)
	items := []string{}
	for i := 1; i <= 20; i++ {
		items = append(items, rssItem(fmt.Sprintf("p%d", i), fmt.Sprintf("https://example.org/p%d", i), fmt.Sprintf("Paper %02d", i), fmt.Sprintf("Evidence %d.", i)))
	}
	feed := feedXML(items...)
	setTransport(h.s, w, func(r *http.Request) (*http.Response, error) {
		return httpResponse(200, feed), nil
	})
	topic := h.call("POST", "/topics", map[string]string{"name": "Explore"}, 201)
	topicID := topic["id"].(string)
	preview := h.call("POST", "/sources/preview", map[string]string{"url": "https://example.org/rss"}, 200)
	h.call("POST", "/topics/"+topicID+"/subscriptions", map[string]any{"preview_id": preview["preview_id"], "initial_days": 30}, 201)
	execute(t, w)
	out := h.call("GET", "/feed?limit=100", nil, 200)
	cards := out["items"].([]any)
	if len(cards) != 20 {
		t.Fatalf("feed size %d", len(cards))
	}
	explored := 0
	for i, raw := range cards {
		card := raw.(map[string]any)
		if card["exploration"] == true {
			explored++
			scores := card["scores"].(map[string]any)
			if scores["relevance"].(float64) < 70 || scores["quality"].(float64) < 70 {
				t.Fatalf("ineligible exploration card at %d: %#v", i, card)
			}
			if i != 5 && i != 12 && i != 18 {
				t.Fatalf("exploration outside reserved slot: %d", i)
			}
		}
	}
	if explored != 3 {
		t.Fatalf("exploration slots=%d want=3", explored)
	}
	strict := h.call("GET", "/feed?limit=100&strict=true", nil, 200)
	for _, raw := range strict["items"].([]any) {
		if raw.(map[string]any)["exploration"] == true {
			t.Fatal("strict feed contains exploration")
		}
	}
}
