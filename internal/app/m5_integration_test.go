package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"info-radar/internal/jobs"
	"info-radar/internal/model"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type invalidModel struct{ calls int }

func (m *invalidModel) Complete(context.Context, string, any) (model.Result, error) {
	m.calls++
	n := 5
	return model.Result{Content: json.RawMessage(`{"bad":true}`), Model: "deepseek-model", Usage: &model.Usage{Prompt: &n, Completion: &n}, Latency: time.Millisecond}, nil
}

func TestM5RunCenterDeveloperModeAndReplay(t *testing.T) {
	h, w, _ := setup(t)
	topic := h.call("POST", "/topics", map[string]string{"name": "Ops Center"}, 201)
	topicID := topic["id"].(string)
	preview := h.call("POST", "/sources/preview", map[string]string{"url": "https://example.org/rss"}, 200)
	sub := h.call("POST", "/topics/"+topicID+"/subscriptions", map[string]any{"preview_id": preview["preview_id"]}, 201)
	execute(t, w)
	runID := sub["run_id"].(string)
	run := h.call("GET", "/runs/"+runID, nil, 200)
	if run["trigger"] != "manual" {
		t.Fatalf("run trigger=%v", run["trigger"])
	}
	steps := run["steps"].([]any)
	if len(steps) != 1 {
		t.Fatalf("steps=%#v", steps)
	}
	step := steps[0].(map[string]any)
	stepID := step["id"].(string)
	if step["diagnostics_available"] != true || step["duration_ms"] == nil {
		t.Fatalf("step diagnostics/duration missing: %#v", step)
	}
	usage := run["usage"].(map[string]any)
	if usage["calls"].(float64) < 1 {
		t.Fatalf("run usage missing: %#v", usage)
	}

	h.call("GET", "/steps/"+stepID+"/diagnostics", nil, 403)
	h.call("POST", "/developer/session", map[string]string{"password": "wrong password"}, 401)
	dev := h.call("POST", "/developer/session", map[string]string{"password": "test password long enough"}, 200)
	if dev["developer_mode"] != true {
		t.Fatalf("developer mode=%#v", dev)
	}
	session := h.call("GET", "/session", nil, 200)
	if session["developer_mode"] != true || session["developer_until"] == nil {
		t.Fatalf("session developer=%#v", session)
	}
	diag := h.call("GET", "/steps/"+stepID+"/diagnostics", nil, 200)
	rawDiag, _ := json.Marshal(diag)
	if strings.Contains(string(rawDiag), "RAW_BODY_DO_NOT_PERSIST_827") || strings.Contains(string(rawDiag), "test password") {
		t.Fatalf("diagnostics leaked raw content or credential: %s", rawDiag)
	}
	diagUsage := diag["usage_calls"].([]any)
	if len(diagUsage) == 0 || diagUsage[0].(map[string]any)["template_version"] == "" {
		t.Fatalf("diagnostics usage=%#v", diagUsage)
	}

	h.call("POST", "/steps/"+stepID+"/replay", map[string]bool{"confirm": false}, 422)
	replay := h.call("POST", "/steps/"+stepID+"/replay", map[string]bool{"confirm": true}, 202)
	if replay["parent_id"] != runID || replay["source_id"] == "" {
		t.Fatalf("replay=%#v", replay)
	}
	replayRun := h.call("GET", "/runs/"+replay["run_id"].(string), nil, 200)
	if replayRun["trigger"] != "replay" || replayRun["parent_id"] != runID {
		t.Fatalf("replay run=%#v", replayRun)
	}
	execute(t, w)
	replayDone := h.call("GET", "/runs/"+replay["run_id"].(string), nil, 200)
	if replayDone["status"] != "succeeded" {
		t.Fatalf("replay status=%v error=%v", replayDone["status"], replayDone["error"])
	}

	h.call("DELETE", "/developer/session", nil, 200)
	h.call("GET", "/steps/"+stepID+"/diagnostics", nil, 403)
	h.call("POST", "/developer/session", map[string]string{"password": "test password long enough"}, 200)
	if _, err := h.db.Exec(`UPDATE auth_session SET developer_until=now()-interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	h.call("GET", "/steps/"+stepID+"/diagnostics", nil, 403)
}

func TestM5ProviderRoutingFallbackAndTest(t *testing.T) {
	h, w, _ := setup(t)
	if _, err := h.db.Exec(`INSERT INTO provider(id,kind,label,model,credential_ref,enabled) VALUES('backup','model','Backup','model-b','M5_BACKUP_KEY',true)`); err != nil {
		t.Fatal(err)
	}
	providers := h.call("GET", "/providers", nil, 200)
	if len(providers["items"].([]any)) < 2 || len(providers["routes"].([]any)) == 0 || len(providers["tasks"].([]any)) != 7 {
		t.Fatalf("providers=%#v", providers)
	}
	var backupRev float64
	for _, raw := range providers["items"].([]any) {
		item := raw.(map[string]any)
		if item["id"] == "backup" {
			backupRev = item["revision"].(float64)
		}
	}
	if backupRev != 1 {
		t.Fatalf("backup revision=%v", backupRev)
	}
	h.call("PUT", "/providers/backup", map[string]any{"credential_ref": "sk-secret-value"}, 422, "If-Match", "1")
	updated := h.call("PUT", "/providers/backup", map[string]any{"label": "Backup Label", "model": "model-b2"}, 200, "If-Match", "1")
	if updated["revision"].(float64) != 2 {
		t.Fatalf("provider update=%#v", updated)
	}
	changes := h.call("GET", "/changes?limit=10", nil, 200)
	var changeID string
	for _, raw := range changes["items"].([]any) {
		item := raw.(map[string]any)
		if item["target"] == "provider/backup" && item["rollback_of"] == nil {
			changeID = item["id"].(string)
			break
		}
	}
	if changeID == "" {
		t.Fatal("provider change log missing")
	}
	h.call("POST", "/changes/"+changeID+"/rollback", nil, 200)
	providers = h.call("GET", "/providers", nil, 200)
	var restored map[string]any
	for _, raw := range providers["items"].([]any) {
		item := raw.(map[string]any)
		if item["id"] == "backup" {
			restored = item
		}
	}
	if restored["label"] != "Backup" || restored["model"] != "model-b" {
		t.Fatalf("provider rollback failed: %#v", restored)
	}
	rev := int64(restored["revision"].(float64))
	route := h.call("PUT", "/providers/backup", map[string]any{"routes": map[string]string{"standard_analysis": "fallback"}}, 200, "If-Match", fmt.Sprint(rev))
	if route["routes"] == nil {
		t.Fatalf("route update=%#v", route)
	}
	if _, err := h.db.Exec(`UPDATE model_route SET primary_provider='deepseek',fallback_provider='backup' WHERE task IN ('standard_analysis','event_compare','relevance')`); err != nil {
		t.Fatal(err)
	}

	primary := &invalidModel{}
	backup := &fakeModel{}
	w.Gateway = &model.Gateway{DB: h.db, UseRoutes: true, Slots: make(chan struct{}, 2), Targets: map[string]*model.Target{
		"deepseek": {Provider: "deepseek", Model: "deepseek-flash", Client: primary},
		"backup":   {Provider: "backup", Model: "model-b", Client: backup},
	}}
	topic := h.call("POST", "/topics", map[string]string{"name": "Routing"}, 201)
	topicID := topic["id"].(string)
	preview := h.call("POST", "/sources/preview", map[string]string{"url": "https://example.org/rss"}, 200)
	sub := h.call("POST", "/topics/"+topicID+"/subscriptions", map[string]any{"preview_id": preview["preview_id"]}, 201)
	execute(t, w)
	run := h.call("GET", "/runs/"+sub["run_id"].(string), nil, 200)
	if run["status"] != "succeeded" {
		t.Fatalf("routed run failed: status=%v error=%v", run["status"], run["error"])
	}
	feed := h.call("GET", "/feed?topic_id="+topicID, nil, 200)
	if feed["total"].(float64) != 2 {
		t.Fatalf("feed total=%v", feed["total"])
	}
	var invalidCalls, backupCalls int
	rows, err := h.db.Query(`SELECT provider,status FROM usage_call WHERE run_id=$1`, sub["run_id"])
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var provider, status string
		if err := rows.Scan(&provider, &status); err != nil {
			t.Fatal(err)
		}
		if provider == "deepseek" && status == "invalid_output" {
			invalidCalls++
		}
		if provider == "backup" && status == "succeeded" {
			backupCalls++
		}
	}
	rows.Close()
	if invalidCalls < 2 || backupCalls < 1 {
		t.Fatalf("fallback usage invalid=%d backup=%d", invalidCalls, backupCalls)
	}

	keyPath := t.TempDir() + "/probe-key"
	if err := os.WriteFile(keyPath, []byte("probe-secret-value"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("M5_PROBE_KEY", keyPath)
	var failProbe atomic.Bool
	probeServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" || r.Header.Get("Authorization") != "Bearer probe-secret-value" {
			w.WriteHeader(401)
			return
		}
		if failProbe.Load() {
			w.WriteHeader(401)
			return
		}
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer probeServer.Close()
	t.Setenv("M5_PROBE_URL", probeServer.URL)
	if _, err := h.db.Exec(`INSERT INTO provider(id,kind,label,model,credential_ref,endpoint_ref,enabled) VALUES('probe','model','Probe','probe-model','M5_PROBE_KEY','M5_PROBE_URL',true)`); err != nil {
		t.Fatal(err)
	}
	probe := h.call("POST", "/providers/probe/test", nil, 200)
	if probe["ok"] != true {
		t.Fatalf("probe=%#v", probe)
	}
	failProbe.Store(true)
	probeErr := h.call("POST", "/providers/probe/test", nil, 422)
	if strings.Contains(fmt.Sprint(probeErr), "probe-secret-value") {
		t.Fatalf("probe error leaked secret: %#v", probeErr)
	}
}

func TestM5ConfigExportImportPreviewCommitAndRollback(t *testing.T) {
	h, _, _ := setup(t)
	keyPath := t.TempDir() + "/secret-key"
	if err := os.WriteFile(keyPath, []byte("M5_SECRET_VALUE_DO_NOT_EXPORT"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("M5_SECRET_REF", keyPath)
	if _, err := h.db.Exec(`INSERT INTO provider(id,kind,label,model,credential_ref,enabled) VALUES('alt','model','Alt','alt-model','M5_SECRET_REF',true)`); err != nil {
		t.Fatal(err)
	}
	topic := h.call("POST", "/topics", map[string]any{"name": "Config Topic", "description": "Original description", "interests": []string{"Database"}, "weights": map[string]float64{"relevance": 40, "interest": 30}}, 201)
	topicID := topic["id"].(string)
	exported := h.call("GET", "/config/export", nil, 200)
	rawExport, _ := json.Marshal(exported)
	if strings.Contains(string(rawExport), "M5_SECRET_VALUE_DO_NOT_EXPORT") {
		t.Fatalf("config export leaked credential: %s", rawExport)
	}
	if !strings.Contains(string(rawExport), "M5_SECRET_REF") || len(exported["topics"].([]any)) == 0 || len(exported["schedules"].([]any)) == 0 {
		t.Fatalf("config export incomplete: %s", rawExport)
	}

	imported := map[string]any{}
	if err := json.Unmarshal(rawExport, &imported); err != nil {
		t.Fatal(err)
	}
	topics := imported["topics"].([]any)
	for _, raw := range topics {
		item := raw.(map[string]any)
		if item["name"] == "Config Topic" {
			item["description"] = "Changed by import"
		}
	}
	topics = append(topics, map[string]any{
		"name": "Imported Topic", "description": "New from config", "enabled": true,
		"config": map[string]any{"interests": []string{"Imported"}, "search_mode": "off"},
	})
	imported["topics"] = topics
	schedules := imported["schedules"].([]any)
	for _, kind := range []string{"subscription", "top10", "brief"} {
		interval := 60
		if kind != "subscription" {
			interval = 1440
		}
		schedules = append(schedules, map[string]any{"topic": "Imported Topic", "kind": kind, "timezone": "Asia/Shanghai", "interval_minutes": interval, "enabled": true})
	}
	imported["schedules"] = schedules
	subscriptions := imported["subscriptions"].([]any)
	subscriptions = append(subscriptions, map[string]any{"topic": "Imported Topic", "connector": "rss", "url": "https://example.org/imported.xml", "enabled": true, "initial_days": 3})
	imported["subscriptions"] = subscriptions

	preview := h.call("POST", "/config/import/preview", map[string]any{"config": imported}, 200)
	if preview["blocking"] != false || preview["requires_new_sources"] != true {
		t.Fatalf("preview=%#v", preview)
	}
	previewID := preview["preview_id"].(string)
	configVersion := int(preview["config_version"].(float64))
	h.call("POST", "/config/import/commit", map[string]any{"preview_id": previewID, "config_version": configVersion, "confirm": false}, 422)
	h.call("POST", "/config/import/commit", map[string]any{"preview_id": previewID, "config_version": configVersion, "confirm": true, "allow_new_sources": false}, 409)
	committed := h.call("POST", "/config/import/commit", map[string]any{"preview_id": previewID, "config_version": configVersion, "confirm": true, "allow_new_sources": true}, 200)
	if committed["applied"] != true || int(committed["config_version"].(float64)) != configVersion+1 {
		t.Fatalf("commit=%#v", committed)
	}
	var description string
	h.db.QueryRow(`SELECT description FROM topic WHERE name='Config Topic'`).Scan(&description)
	if description != "Changed by import" {
		t.Fatalf("topic not updated: %q", description)
	}
	var importedTopicID string
	if err := h.db.QueryRow(`SELECT id::text FROM topic WHERE name='Imported Topic'`).Scan(&importedTopicID); err != nil {
		t.Fatal(err)
	}
	var sourceCount, subCount, scheduleCount int
	h.db.QueryRow(`SELECT count(*) FROM source WHERE canonical_url='https://example.org/imported.xml'`).Scan(&sourceCount)
	h.db.QueryRow(`SELECT count(*) FROM topic_source ts JOIN topic t ON t.id=ts.topic_id WHERE t.name='Imported Topic'`).Scan(&subCount)
	h.db.QueryRow(`SELECT count(*) FROM schedule WHERE topic_id=$1`, importedTopicID).Scan(&scheduleCount)
	if sourceCount != 1 || subCount != 1 || scheduleCount != 3 {
		t.Fatalf("import applied source=%d sub=%d schedules=%d", sourceCount, subCount, scheduleCount)
	}

	changes := h.call("GET", "/changes?limit=10", nil, 200)
	var configChangeID string
	for _, raw := range changes["items"].([]any) {
		item := raw.(map[string]any)
		if item["target"] == "config" && item["rollback_of"] == nil {
			configChangeID = item["id"].(string)
			break
		}
	}
	if configChangeID == "" {
		t.Fatal("config change log missing")
	}
	h.call("POST", "/changes/"+configChangeID+"/rollback", nil, 200)
	h.db.QueryRow(`SELECT description FROM topic WHERE name='Config Topic'`).Scan(&description)
	if description != "Original description" {
		t.Fatalf("config rollback did not restore description: %q", description)
	}

	conflictConfig := map[string]any{}
	if err := json.Unmarshal(rawExport, &conflictConfig); err != nil {
		t.Fatal(err)
	}
	conflictSchedules := conflictConfig["schedules"].([]any)
	conflictSchedules = append(conflictSchedules, map[string]any{"topic": "Missing Topic", "kind": "subscription", "timezone": "Asia/Shanghai", "interval_minutes": 60, "enabled": true})
	conflictConfig["schedules"] = conflictSchedules
	conflictPreview := h.call("POST", "/config/import/preview", map[string]any{"config": conflictConfig}, 200)
	if conflictPreview["blocking"] != true || len(conflictPreview["missing_refs"].([]any)) == 0 {
		t.Fatalf("conflict preview=%#v", conflictPreview)
	}
	h.call("POST", "/config/import/commit", map[string]any{
		"preview_id": conflictPreview["preview_id"], "config_version": int(conflictPreview["config_version"].(float64)), "confirm": true,
	}, 422)
	_ = topicID
}

func TestM5UsageReportFiltersAndMetrics(t *testing.T) {
	h, w, _ := setup(t)
	topic := h.call("POST", "/topics", map[string]string{"name": "Usage M5"}, 201)
	topicID := topic["id"].(string)
	preview := h.call("POST", "/sources/preview", map[string]string{"url": "https://example.org/rss"}, 200)
	sub := h.call("POST", "/topics/"+topicID+"/subscriptions", map[string]any{"preview_id": preview["preview_id"]}, 201)
	execute(t, w)
	runID := sub["run_id"].(string)
	if _, err := h.db.Exec(`INSERT INTO usage_call(run_id,scope,task,provider,model,status,tokens,latency_ms,cost,currency,template_version,called_at) VALUES
		($1,'topic/'||$2,'relevance','alt','alt-model','failed',NULL,1200,NULL,NULL,'relevance.v1',now()),
		($1,'topic/'||$2,'relevance','alt','alt-model','succeeded','{"prompt_tokens":100,"completion_tokens":20,"prompt_cache_hit_tokens":10,"prompt_cache_miss_tokens":90}',500,0.001,'USD','relevance.v1',now())`, runID, topicID); err != nil {
		t.Fatal(err)
	}
	usage := h.call("GET", "/usage?provider=alt&task=relevance", nil, 200)
	groups := usage["groups"].([]any)
	if len(groups) != 2 {
		t.Fatalf("groups=%#v", groups)
	}
	var usd, missing map[string]any
	for _, raw := range groups {
		group := raw.(map[string]any)
		if group["currency"] == "USD" {
			usd = group
		} else if group["currency"] == nil {
			missing = group
		}
	}
	if usd == nil || missing == nil {
		t.Fatalf("groups not split by currency: %#v", groups)
	}
	if usd["calls"].(float64) != 1 || usd["succeeded_calls"].(float64) != 1 || usd["failed_calls"].(float64) != 0 ||
		usd["unknown_usage_calls"].(float64) != 0 || usd["unknown_cost_calls"].(float64) != 0 ||
		usd["input_tokens"].(float64) != 100 || usd["output_tokens"].(float64) != 20 ||
		usd["cache_hit_tokens"].(float64) != 10 || usd["cache_miss_tokens"].(float64) != 90 ||
		usd["avg_latency_ms"].(float64) != 500 || usd["max_latency_ms"].(float64) != 500 ||
		usd["provider"] != "alt" || usd["estimated_cost"].(float64) != 0.001 {
		t.Fatalf("usd group metrics=%#v", usd)
	}
	if missing["calls"].(float64) != 1 || missing["failed_calls"].(float64) != 1 || missing["succeeded_calls"].(float64) != 0 ||
		missing["unknown_usage_calls"].(float64) != 1 || missing["unknown_cost_calls"].(float64) != 1 ||
		missing["input_tokens"] != nil || missing["estimated_cost"] != nil ||
		missing["avg_latency_ms"].(float64) != 1200 || missing["max_latency_ms"].(float64) != 1200 ||
		missing["provider"] != "alt" {
		t.Fatalf("missing-currency group metrics=%#v", missing)
	}
	today := usage["today"].(map[string]any)
	todaySummary := today["summary"].([]any)
	if len(todaySummary) != 2 {
		t.Fatalf("today summary=%#v", today)
	}
	var todayUSD, todayMissing bool
	for _, raw := range todaySummary {
		item := raw.(map[string]any)
		if item["currency"] == "USD" && item["calls"].(float64) == 1 && item["estimated_cost"].(float64) == 0.001 {
			todayUSD = true
		}
		if item["currency"] == nil && item["calls"].(float64) == 1 && item["unknown_cost_calls"].(float64) == 1 {
			todayMissing = true
		}
	}
	if !todayUSD || !todayMissing {
		t.Fatalf("today summary=%#v", todaySummary)
	}
	summary := usage["summary"].([]any)
	if len(summary) != 2 {
		t.Fatalf("summary=%#v", summary)
	}
	h.call("GET", "/usage?timezone=Invalid/Zone", nil, 422)
	h.call("GET", "/usage?limit=0", nil, 422)
	_ = jobs.Worker{}
}
