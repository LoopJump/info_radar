package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"info-radar/internal/collector"
	"info-radar/internal/model"
	"info-radar/internal/search"
	"net/url"
	"sort"
	"strings"
	"time"
)

type topicConfig struct {
	Interests        []string `json:"interests"`
	Exclude          []string `json:"exclude"`
	SearchMode       string   `json:"search_mode"`
	AllowedProviders []string `json:"allowed_providers"`
	SearchQueries    []string `json:"search_queries"`
	SearchWindowDays int      `json:"search_window_days"`
}

func parseTopicConfig(raw json.RawMessage) topicConfig {
	cfg := topicConfig{SearchMode: "off", SearchWindowDays: 7}
	_ = json.Unmarshal(raw, &cfg)
	if cfg.SearchMode == "" {
		cfg.SearchMode = "off"
	}
	if cfg.SearchWindowDays <= 0 || cfg.SearchWindowDays > 365 {
		cfg.SearchWindowDays = 7
	}
	return cfg
}

func normalizeQuery(q string) string {
	return strings.ToLower(strings.Join(strings.Fields(q), " "))
}

func searchHome(provider string) string {
	switch provider {
	case "brave":
		return "https://search.brave.com/"
	case "tavily":
		return "https://tavily.com/"
	default:
		safe := strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' {
				return r
			}
			return -1
		}, strings.ToLower(provider))
		if safe == "" {
			safe = "unknown"
		}
		return "https://" + safe + ".example/"
	}
}

func (w *Worker) runSearch(ctx context.Context, r Run, discovery bool) (any, error) {
	topic, err := w.loadTopic(ctx, r.Topic)
	if err != nil {
		return nil, err
	}
	cfg := parseTopicConfig(topic.Config)
	registry := w.searchRegistry()
	allowed := []string{}
	seenAllowed := map[string]bool{}
	for _, name := range cfg.AllowedProviders {
		name = strings.TrimSpace(strings.ToLower(name))
		if name == "" || seenAllowed[name] {
			continue
		}
		seenAllowed[name] = true
		allowed = append(allowed, name)
	}
	if len(allowed) == 0 {
		return map[string]any{"queries": 0, "rounds": 0, "unique_candidates": 0, "processed": 0, "skipped": true, "reason": "no_allowed_search_providers", "discovery": discovery, "coverage_note": "主题未授权任何搜索服务，本轮搜索已跳过"}, nil
	}
	configured := []string{}
	skipped := []string{}
	providers := map[string]search.Provider{}
	for _, name := range allowed {
		p, ok := registry.Get(name)
		if !ok || !p.Configured() {
			skipped = append(skipped, name)
			continue
		}
		configured = append(configured, name)
		providers[name] = p
	}
	if len(configured) == 0 {
		return map[string]any{"queries": 0, "rounds": 0, "unique_candidates": 0, "processed": 0, "skipped": true, "reason": "no_configured_search_provider", "allowed_providers": allowed, "skipped_providers": skipped, "discovery": discovery, "coverage_note": "允许的搜索服务均未配置凭证，本轮搜索已跳过"}, nil
	}
	now := time.Now().UTC()
	window := search.Window{Start: timePtr(now.AddDate(0, 0, -cfg.SearchWindowDays)), End: &now}
	maxRounds := 1
	if cfg.SearchMode == "multi_round" {
		maxRounds = 3
	}
	seenQueries := map[string]bool{}
	seenURLs := map[string]bool{}
	totalQueries, totalCandidates, processed, rounds, rejected := 0, 0, 0, 0, 0
	previousQueries := []model.SearchQuery{}
	recentHits := []string{}
	started := time.Now()
	var firstErr error
	staticMode := (cfg.SearchMode == "static" || cfg.SearchMode == "off") && len(cfg.SearchQueries) > 0
	for round := 1; round <= maxRounds; round++ {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if totalQueries >= 15 || totalCandidates >= 100 || time.Since(started) >= 300*time.Second {
			break
		}
		remaining := 15 - totalQueries
		maxQueries := 6
		if remaining < maxQueries {
			maxQueries = remaining
		}
		var planned []model.SearchQuery
		if round == 1 && staticMode {
			planned = staticPlan(cfg.SearchQueries, configured, maxQueries)
		} else {
			var err error
			planned, err = w.planSearch(ctx, r, topic, cfg, configured, round, maxQueries, previousQueries, recentHits, window)
			if err != nil {
				if round == 1 && len(previousQueries) == 0 && !staticMode {
					return nil, err
				}
				firstErr = err
				break
			}
		}
		queries := []model.SearchQuery{}
		for _, q := range planned {
			q.Provider = strings.TrimSpace(strings.ToLower(q.Provider))
			q.Query = strings.TrimSpace(q.Query)
			q.Purpose = strings.TrimSpace(q.Purpose)
			if q.Provider == "" || q.Query == "" {
				continue
			}
			if _, ok := providers[q.Provider]; !ok {
				rejected++
				continue
			}
			key := q.Provider + "\x00" + normalizeQuery(q.Query) + "\x00" + windowKey(window)
			if seenQueries[key] {
				continue
			}
			seenQueries[key] = true
			queries = append(queries, q)
			if len(queries) >= maxQueries {
				break
			}
		}
		if len(queries) == 0 {
			break
		}
		roundNew := 0
		for _, q := range queries {
			if totalQueries >= 15 || totalCandidates >= 100 || time.Since(started) >= 300*time.Second || ctx.Err() != nil {
				break
			}
			provider := providers[q.Provider]
			queryID, err := w.startSearchQuery(ctx, r.ID, round, q, window)
			if err != nil {
				return nil, errors.New("search_query_save_failed")
			}
			resp, callErr := provider.Search(ctx, q.Query, window)
			totalQueries++
			if callErr != nil {
				_ = w.finishSearchQuery(ctx, queryID, 0, 0, resp.Duration, "failed", callErr.Error())
				if firstErr == nil || retryable(callErr) {
					firstErr = callErr
				}
				continue
			}
			newResults := []search.Result{}
			for _, res := range resp.Items {
				if res.URL == "" || seenURLs[res.URL] {
					continue
				}
				if totalCandidates+len(newResults) >= 100 {
					break
				}
				seenURLs[res.URL] = true
				newResults = append(newResults, res)
			}
			totalCandidates += len(newResults)
			roundNew += len(newResults)
			_ = w.finishSearchQuery(ctx, queryID, len(resp.Items), len(newResults), resp.Duration, "succeeded", "")
			var handled int
			var handleErr error
			if discovery {
				handled, handleErr = w.storeCandidates(ctx, r.Topic, q, newResults)
			} else {
				handled, handleErr = w.ingestSearchResults(ctx, r, topic, q.Provider, newResults)
			}
			processed += handled
			if handleErr != nil && (firstErr == nil || retryable(handleErr)) {
				firstErr = handleErr
			}
			for _, res := range newResults {
				if len(recentHits) >= 20 {
					break
				}
				recentHits = append(recentHits, res.Title+" | "+res.URL)
			}
		}
		rounds = round
		previousQueries = append(previousQueries, queries...)
		if roundNew == 0 {
			break
		}
		if staticMode {
			break
		}
	}
	result := map[string]any{"queries": totalQueries, "rounds": rounds, "unique_candidates": totalCandidates, "processed": processed, "allowed_providers": configured, "skipped_providers": skipped, "rejected_queries": rejected, "discovery": discovery, "coverage_note": "主动搜索仅表示本轮命中，不计算为订阅覆盖率；未授权或未配置的搜索服务不会被调用"}
	if firstErr != nil {
		return result, firstErr
	}
	return result, nil
}

func timePtr(t time.Time) *time.Time { return &t }

func windowKey(w search.Window) string {
	s, e := "", ""
	if w.Start != nil {
		s = w.Start.UTC().Format(time.RFC3339)
	}
	if w.End != nil {
		e = w.End.UTC().Format(time.RFC3339)
	}
	return s + "/" + e
}

func staticPlan(queries []string, configured []string, max int) []model.SearchQuery {
	if len(configured) == 0 {
		return nil
	}
	out := []model.SearchQuery{}
	for _, q := range queries {
		q = strings.TrimSpace(q)
		if q == "" {
			continue
		}
		out = append(out, model.SearchQuery{Provider: configured[0], Query: q, Purpose: "主题配置的静态查询"})
		if len(out) >= max {
			break
		}
	}
	return out
}

func (w *Worker) planSearch(ctx context.Context, r Run, topic topicInfo, cfg topicConfig, allowed []string, round, maxQueries int, previous []model.SearchQuery, hits []string, window search.Window) ([]model.SearchQuery, error) {
	input := map[string]any{
		"topic":             map[string]any{"name": topic.Name, "description": topic.Description, "config": json.RawMessage(topic.Config)},
		"allowed_providers": allowed,
		"round":             round,
		"max_queries":       maxQueries,
		"window_start":      window.Start,
		"window_end":        window.End,
		"previous_queries":  previous,
		"recent_hits":       hits,
	}
	raw, err := w.Gateway.Call(ctx, r.ID, "topic/"+r.Topic, "search_plan", model.SearchPlanPrompt, input, model.ValidateSearchPlan)
	if err != nil {
		return nil, err
	}
	var plan model.SearchPlan
	if json.Unmarshal(raw, &plan) != nil {
		return nil, errors.New("model_schema_invalid")
	}
	return plan.Queries, nil
}

func (w *Worker) startSearchQuery(ctx context.Context, runID string, round int, q model.SearchQuery, window search.Window) (string, error) {
	var id string
	err := w.DB.QueryRowContext(ctx, `INSERT INTO search_query(run_id,round,provider,query,window_start,window_end,status) VALUES($1,$2,$3,$4,$5,$6,'pending') RETURNING id`, runID, round, q.Provider, q.Query, window.Start, window.End).Scan(&id)
	return id, err
}

func (w *Worker) finishSearchQuery(ctx context.Context, id string, hits, newCount int, duration time.Duration, status, errText string) error {
	var err any
	if errText != "" {
		err = errText
	}
	_, e := w.DB.ExecContext(ctx, `UPDATE search_query SET hit_count=$1,new_count=$2,duration_ms=$3,status=$4,error=$5 WHERE id=$6`, hits, newCount, duration.Milliseconds(), status, err, id)
	return e
}

func (w *Worker) storeCandidates(ctx context.Context, topicID string, q model.SearchQuery, results []search.Result) (int, error) {
	handled := 0
	for _, res := range results {
		u, err := url.Parse(res.URL)
		if err != nil || u.Hostname() == "" {
			continue
		}
		root := u.Scheme + "://" + strings.ToLower(u.Hostname()) + "/"
		canonical, err := collector.Canonical(root)
		if err != nil {
			continue
		}
		links := []string{}
		var existing []byte
		if err := w.DB.QueryRowContext(ctx, `SELECT sample_links FROM source_candidate WHERE topic_id=$1 AND canonical_url=$2`, topicID, canonical).Scan(&existing); err == nil {
			_ = json.Unmarshal(existing, &links)
		}
		found := false
		for _, l := range links {
			if l == res.URL {
				found = true
				break
			}
		}
		if !found {
			links = append(links, res.URL)
		}
		if len(links) > 5 {
			links = links[:5]
		}
		rawLinks, _ := json.Marshal(links)
		reason := q.Purpose
		if reason == "" {
			reason = "搜索发现候选来源"
		}
		title := strings.ToLower(u.Hostname())
		_, err = w.DB.ExecContext(ctx, `INSERT INTO source_candidate(topic_id,url,canonical_url,title,reason,sample_links,provider,query) VALUES($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT(topic_id,canonical_url) DO UPDATE SET sample_links=excluded.sample_links,reason=excluded.reason,provider=excluded.provider,query=excluded.query WHERE source_candidate.state='pending'`, topicID, root, canonical, title, reason, string(rawLinks), q.Provider, q.Query)
		if err != nil {
			return handled, errors.New("candidate_save_failed")
		}
		handled++
	}
	return handled, nil
}

func (w *Worker) ingestSearchResults(ctx context.Context, r Run, topic topicInfo, provider string, results []search.Result) (int, error) {
	if len(results) == 0 {
		return 0, nil
	}
	var sourceID string
	if err := w.DB.QueryRowContext(ctx, `INSERT INTO source(connector,canonical_url,scope_key) VALUES('search',$1,'') ON CONFLICT(connector,canonical_url,scope_key) DO UPDATE SET canonical_url=excluded.canonical_url RETURNING id`, searchHome(provider)).Scan(&sourceID); err != nil {
		return 0, errors.New("search_source_unavailable")
	}
	items := make([]collector.Item, 0, len(results))
	for _, res := range results {
		title := strings.TrimSpace(res.Title)
		if title == "" {
			continue
		}
		text := strings.TrimSpace(res.Snippet)
		if text == "" {
			text = title
		}
		items = append(items, collector.Item{Key: res.URL, URL: res.URL, Title: title, Published: res.Published, Authors: []string{}, Text: text, Fingerprint: collector.Fingerprint(title, text)})
	}
	ids, err := w.ingestPage(ctx, r, sourceID, items, "search", r.ID)
	if err != nil {
		return 0, err
	}
	processed := 0
	var firstErr error
	for i, item := range items {
		if ctx.Err() != nil {
			return processed, ctx.Err()
		}
		if err := w.analyze(ctx, r, ids[i], item, topic); err != nil {
			if firstErr == nil || retryable(err) {
				firstErr = err
			}
			if errors.Is(err, ErrLease) {
				return processed, err
			}
		} else {
			processed++
		}
	}
	return processed, firstErr
}

// sortedKeys is a small helper used in tests to keep diagnostics deterministic.
func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
