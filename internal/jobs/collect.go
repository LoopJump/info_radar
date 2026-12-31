package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/lib/pq"
	"info-radar/internal/collector"
	"info-radar/internal/model"
	"info-radar/internal/personal"
	"info-radar/internal/ranking"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type subscription struct {
	ID, Source, URL, Connector string
	Config                     json.RawMessage
	Rules                      json.RawMessage
	RuleVersion                int
	Days                       int
	Created                    time.Time
	Initialized                bool
	Baseline                   []string
	Checkpoint                 struct {
		ETag        string `json:"etag"`
		Modified    string `json:"modified"`
		Fingerprint string `json:"fingerprint"`
		Cursor      string `json:"cursor"`
		Count       int    `json:"count"`
	}
}

func (w *Worker) loadSubscriptions(ctx context.Context, topic, subscriptionID, sourceID string) ([]subscription, error) {
	rows, err := w.DB.QueryContext(ctx, `SELECT ts.id,ts.source_id,s.canonical_url,s.connector,coalesce(s.config,'{}'::jsonb),coalesce(sr.rules,'{}'::jsonb),coalesce(sr.version,0),ts.initial_days,ts.created_at,ts.initialized,ts.baseline_keys,coalesce(ts.checkpoint,'{}') FROM topic_source ts JOIN source s ON s.id=ts.source_id JOIN topic t ON t.id=ts.topic_id LEFT JOIN LATERAL (SELECT rules,version FROM source_rule WHERE source_id=s.id AND active ORDER BY version DESC LIMIT 1) sr ON true WHERE ts.topic_id=$1 AND ts.enabled AND t.enabled AND ($2='' OR ts.id::text=$2) AND ($3='' OR ts.source_id::text=$3) ORDER BY ts.id`, topic, subscriptionID, sourceID)
	if err != nil {
		return nil, errors.New("subscriptions_unavailable")
	}
	defer rows.Close()
	subs := []subscription{}
	for rows.Next() {
		var s subscription
		var baseline, checkpoint []byte
		if err := rows.Scan(&s.ID, &s.Source, &s.URL, &s.Connector, &s.Config, &s.Rules, &s.RuleVersion, &s.Days, &s.Created, &s.Initialized, &baseline, &checkpoint); err != nil {
			return nil, errors.New("subscriptions_unavailable")
		}
		_ = json.Unmarshal(baseline, &s.Baseline)
		_ = json.Unmarshal(checkpoint, &s.Checkpoint)
		subs = append(subs, s)
	}
	if err := rows.Err(); err != nil {
		return nil, errors.New("subscriptions_unavailable")
	}
	return subs, nil
}

type topicInfo struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Config      json.RawMessage `json:"config"`
}

func (w *Worker) loadTopic(ctx context.Context, id string) (topicInfo, error) {
	var topic topicInfo
	err := w.DB.QueryRowContext(ctx, `SELECT name,description,config FROM topic WHERE id=$1`, id).Scan(&topic.Name, &topic.Description, &topic.Config)
	if err != nil {
		return topic, errors.New("topic_unavailable")
	}
	return topic, nil
}

func (w *Worker) collect(ctx context.Context, r Run) (any, error) {
	var params struct {
		Subscription string `json:"subscription_id"`
		SourceID     string `json:"source_id"`
	}
	if json.Unmarshal(r.Params, &params) != nil {
		return nil, errors.New("invalid_task")
	}
	subs, err := w.loadSubscriptions(ctx, r.Topic, params.Subscription, params.SourceID)
	if err != nil {
		return nil, err
	}
	topic, err := w.loadTopic(ctx, r.Topic)
	if err != nil {
		return nil, err
	}
	failed, totalReady := 0, 0
	canRetry := false
	var retryDelay time.Duration
	for _, s := range subs {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		started := time.Now()
		ready, sourceErr := w.source(ctx, r, s, topic)
		totalReady += ready
		status := "succeeded"
		var errorCode any
		if sourceErr != nil {
			failed++
			status = "failed"
			errorCode = sourceErr.Error()
			canRetry = canRetry || retryable(sourceErr)
			var advised interface{ RetryAfter() time.Duration }
			if errors.As(sourceErr, &advised) && advised.RetryAfter() > retryDelay {
				retryDelay = advised.RetryAfter()
			}
		}
		diag := map[string]any{"connector": s.Connector, "url": sanitizeSourceURL(s.URL), "rule_version": s.RuleVersion, "initialized": s.Initialized, "origin": "subscription"}
		if sourceErr != nil {
			diag["error"] = sourceErr.Error()
		}
		if err := w.saveStep(ctx, r, s, status, ready, errorCode, time.Since(started), diag, true); err != nil {
			return nil, err
		}
	}
	result := map[string]any{"sources": len(subs), "succeeded_sources": len(subs) - failed, "failed_sources": failed, "processed": totalReady, "coverage_note": "仅覆盖各来源当前可提供的条目；没有证据的条目保持待处理，历史完整性取决于来源能力"}
	if failed > 0 {
		return result, &partialError{Failed: failed, Total: len(subs), Retry: canRetry, Delay: retryDelay}
	}
	return result, nil
}

func sanitizeSourceURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

func (w *Worker) saveStep(ctx context.Context, r Run, s subscription, status string, count int, errorCode any, duration time.Duration, diagnostics map[string]any, updateSource bool) error {
	tx, err := w.DB.BeginTx(ctx, nil)
	if err != nil {
		return errors.New("step_save_failed")
	}
	defer tx.Rollback()
	if err := Fence(ctx, tx, r); err != nil {
		return err
	}
	diagRaw, _ := json.Marshal(diagnostics)
	if _, err := tx.ExecContext(ctx, `INSERT INTO run_step(run_id,source_id,status,count,error_code,duration_ms,diagnostics) VALUES($1,$2,$3,$4,$5,$6,$7)`, r.ID, s.Source, status, count, errorCode, duration.Milliseconds(), string(diagRaw)); err != nil {
		return errors.New("step_save_failed")
	}
	if updateSource {
		if _, err := tx.ExecContext(ctx, `UPDATE topic_source SET last_error=$1 WHERE id=$2`, errorCode, s.ID); err != nil {
			return errors.New("step_save_failed")
		}
	}
	if err := tx.Commit(); err != nil {
		return errors.New("step_save_failed")
	}
	return nil
}

func (w *Worker) fetchSubscription(ctx context.Context, s subscription, etag, modified string) (collector.Page, error) {
	engine := w.collectorEngine()
	req := collector.Request{Connector: s.Connector, URL: s.URL, Rules: s.Rules, Config: s.Config, ETag: etag, Modified: modified, Cursor: s.Checkpoint.Cursor, Limit: 100}
	page, err := engine.Fetch(ctx, req)
	if err != nil && s.Connector == "web" && (strings.Contains(err.Error(), "web_rules_unmatched") || strings.Contains(err.Error(), "invalid_web_rules")) {
		if repaired, repairErr := w.repairWeb(ctx, s); repairErr == nil {
			s.Rules = repaired
			page, err = engine.Fetch(ctx, collector.Request{Connector: s.Connector, URL: s.URL, Rules: s.Rules, Config: s.Config, Limit: 100})
		}
	}
	return page, err
}

func (w *Worker) repairWeb(ctx context.Context, s subscription) (json.RawMessage, error) {
	if s.Connector != "web" || s.RuleVersion == 0 {
		return nil, errors.New("web_rules_unmatched")
	}
	oldRules, err := collector.ValidateWebRules(s.Rules)
	if err != nil {
		return nil, err
	}
	newRules, validation, err := w.collectorEngine().RepairWeb(ctx, s.URL, oldRules)
	if err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(newRules)
	valRaw, _ := json.Marshal(validation)
	tx, err := w.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, errors.New("rule_repair_failed")
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE source_rule SET active=false WHERE source_id=$1 AND active`, s.Source); err != nil {
		return nil, errors.New("rule_repair_failed")
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO source_rule(source_id,version,rules,validation,active) VALUES($1,$2,$3,$4,true)`, s.Source, s.RuleVersion+1, string(raw), string(valRaw)); err != nil {
		return nil, errors.New("rule_repair_failed")
	}
	beforeRaw, _ := json.Marshal(oldRules)
	afterRaw, _ := json.Marshal(newRules)
	diff, _ := json.Marshal(map[string]any{"before": map[string]any{"rules": json.RawMessage(beforeRaw)}, "after": map[string]any{"rules": json.RawMessage(afterRaw)}})
	if _, err := tx.ExecContext(ctx, `INSERT INTO change_log(target,actor,before_version,after_version,diff,validation) VALUES($1,'system',$2,$3,$4,$5)`, "source_rule/"+s.Source, strconv.Itoa(s.RuleVersion), strconv.Itoa(s.RuleVersion+1), string(diff), string(valRaw)); err != nil {
		return nil, errors.New("rule_repair_failed")
	}
	if _, err := tx.ExecContext(ctx, `UPDATE config_state SET version=version+1,updated_at=now()`); err != nil {
		return nil, errors.New("rule_repair_failed")
	}
	if err := tx.Commit(); err != nil {
		return nil, errors.New("rule_repair_failed")
	}
	s.RuleVersion++
	return raw, nil
}

func (w *Worker) source(ctx context.Context, r Run, s subscription, topic any) (int, error) {
	etag, modified, fingerprint := s.Checkpoint.ETag, s.Checkpoint.Modified, s.Checkpoint.Fingerprint
	var pending bool
	if err := w.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM topic_article ta JOIN occurrence o ON o.article_id=ta.article_id WHERE ta.topic_id=$1 AND o.source_id=$2 AND ta.visibility='pending')`, r.Topic, s.Source).Scan(&pending); err != nil {
		return 0, errors.New("pending_lookup_failed")
	}
	if pending {
		etag = ""
		modified = ""
		fingerprint = ""
	}
	page, err := w.fetchSubscription(ctx, s, etag, modified)
	if err != nil {
		return 0, err
	}
	if page.NotModified || (page.Fingerprint != "" && page.Fingerprint == fingerprint && !pending) {
		return 0, w.checkpoint(ctx, r, s, page.ETag, page.Modified, s.Checkpoint.Count, page.Fingerprint)
	}
	if len(page.Items) == 0 && s.Checkpoint.Count > 0 {
		if s.Connector == "web" && s.RuleVersion > 0 {
			if repaired, repairErr := w.repairWeb(ctx, s); repairErr == nil {
				s.Rules = repaired
				page, err = w.collectorEngine().Fetch(ctx, collector.Request{Connector: s.Connector, URL: s.URL, Rules: s.Rules, Config: s.Config, Limit: 100})
				if err != nil {
					return 0, err
				}
			} else {
				return 0, errors.New("web_rules_unmatched")
			}
		}
		if len(page.Items) == 0 {
			return 0, errors.New("source_unexpected_empty")
		}
	}
	baseline := map[string]bool{}
	for _, k := range s.Baseline {
		baseline[k] = true
	}
	eligible := []collector.Item{}
	for _, item := range page.Items {
		if collector.PublicURL(item.URL) != nil {
			continue
		}
		if !s.Initialized {
			if s.Days == 0 && baseline[item.Key] {
				continue
			}
			if s.Days > 0 && item.Published != nil && item.Published.Before(s.Created.Add(-time.Duration(s.Days)*24*time.Hour)) {
				continue
			}
		}
		eligible = append(eligible, item)
	}
	origin := "subscription"
	if !s.Initialized && s.Days > 0 {
		origin = "backfill"
	}
	ids, err := w.ingestPage(ctx, r, s.Source, eligible, origin, r.ID)
	if err != nil {
		return 0, err
	}
	processed := 0
	var firstErr error
	for i, item := range eligible {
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
	if firstErr != nil {
		return processed, firstErr
	}
	return processed, w.checkpoint(ctx, r, s, page.ETag, page.Modified, len(page.Items), page.Fingerprint)
}

func (w *Worker) ingestPage(ctx context.Context, r Run, sourceID string, items []collector.Item, origin, runID string) ([]string, error) {
	tx, err := w.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, errors.New("ingest_begin_failed")
	}
	defer tx.Rollback()
	if err := Fence(ctx, tx, r); err != nil {
		return nil, err
	}
	ids := make([]string, len(items))
	for i, item := range items {
		var id string
		err := tx.QueryRowContext(ctx, `SELECT article_id FROM occurrence WHERE source_id=$1 AND external_key=$2`, sourceID, item.Key).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			fp := item.Fingerprint
			if fp == "" {
				fp = collector.Fingerprint(item.Title, item.Text)
			}
			err = tx.QueryRowContext(ctx, `INSERT INTO article(canonical_url,title_original,authors,published_at,fingerprint) VALUES($1,$2,$3,$4,$5) ON CONFLICT(canonical_url) DO UPDATE SET canonical_url=excluded.canonical_url,fingerprint=coalesce(article.fingerprint,excluded.fingerprint) RETURNING id`, item.URL, item.Title, pq.Array(item.Authors), item.Published, fp).Scan(&id)
		}
		if err != nil {
			return nil, errors.New("article_save_failed")
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO occurrence(article_id,source_id,external_key,original_url,run_id) VALUES($1,$2,$3,$4,$5) ON CONFLICT(source_id,external_key) DO NOTHING`, id, sourceID, item.Key, item.URL, runID); err != nil {
			return nil, errors.New("occurrence_save_failed")
		}
		if err := tx.QueryRowContext(ctx, `SELECT article_id FROM occurrence WHERE source_id=$1 AND external_key=$2`, sourceID, item.Key).Scan(&id); err != nil {
			return nil, errors.New("occurrence_lookup_failed")
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO topic_article(topic_id,article_id,origin) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, r.Topic, id, origin); err != nil {
			return nil, errors.New("association_save_failed")
		}
		ids[i] = id
	}
	if err := tx.Commit(); err != nil {
		return nil, errors.New("ingest_commit_failed")
	}
	return ids, nil
}

func (w *Worker) checkpoint(ctx context.Context, r Run, s subscription, etag, modified string, count int, fingerprint string) error {
	tx, err := w.DB.BeginTx(ctx, nil)
	if err != nil {
		return errors.New("checkpoint_begin_failed")
	}
	defer tx.Rollback()
	if err := Fence(ctx, tx, r); err != nil {
		return err
	}
	b, _ := json.Marshal(map[string]any{"etag": etag, "modified": modified, "fingerprint": fingerprint, "count": count})
	if _, err := tx.ExecContext(ctx, `UPDATE topic_source SET checkpoint=$1,initialized=true,last_success_at=now(),last_error=NULL WHERE id=$2`, string(b), s.ID); err != nil {
		return errors.New("checkpoint_save_failed")
	}
	return tx.Commit()
}

func (w *Worker) backfill(ctx context.Context, r Run) (any, error) {
	var params struct {
		Range struct {
			Start time.Time `json:"start"`
			End   time.Time `json:"end"`
		} `json:"range"`
		SourceID string `json:"source_id"`
	}
	if json.Unmarshal(r.Params, &params) != nil || params.Range.Start.IsZero() || params.Range.End.IsZero() || !params.Range.End.After(params.Range.Start) {
		return nil, errors.New("invalid_backfill_range")
	}
	subs, err := w.loadSubscriptions(ctx, r.Topic, "", params.SourceID)
	if err != nil {
		return nil, err
	}
	topic, err := w.loadTopic(ctx, r.Topic)
	if err != nil {
		return nil, err
	}
	failed, processed := 0, 0
	canRetry := false
	var retryDelay time.Duration
	for _, s := range subs {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		started := time.Now()
		ready, sourceErr := w.backfillSource(ctx, r, s, topic, params.Range.Start, params.Range.End)
		processed += ready
		status := "succeeded"
		var errorCode any
		if sourceErr != nil {
			failed++
			status = "failed"
			errorCode = sourceErr.Error()
			canRetry = canRetry || retryable(sourceErr)
			var advised interface{ RetryAfter() time.Duration }
			if errors.As(sourceErr, &advised) && advised.RetryAfter() > retryDelay {
				retryDelay = advised.RetryAfter()
			}
		}
		diag := map[string]any{"connector": s.Connector, "url": sanitizeSourceURL(s.URL), "rule_version": s.RuleVersion, "initialized": s.Initialized, "origin": "backfill", "range_start": params.Range.Start, "range_end": params.Range.End}
		if sourceErr != nil {
			diag["error"] = sourceErr.Error()
		}
		if err := w.saveStep(ctx, r, s, status, ready, errorCode, time.Since(started), diag, false); err != nil {
			return nil, err
		}
	}
	result := map[string]any{"sources": len(subs), "succeeded_sources": len(subs) - failed, "failed_sources": failed, "processed": processed, "range_start": params.Range.Start, "range_end": params.Range.End, "coverage_note": "回溯仅使用来源当前可提供的条目，实际覆盖范围可能小于请求区间；回溯不推进日常增量游标"}
	if failed > 0 {
		return result, &partialError{Failed: failed, Total: len(subs), Retry: canRetry, Delay: retryDelay}
	}
	return result, nil
}

func (w *Worker) backfillSource(ctx context.Context, r Run, s subscription, topic any, start, end time.Time) (int, error) {
	page, err := w.collectorEngine().Fetch(ctx, collector.Request{Connector: s.Connector, URL: s.URL, Rules: s.Rules, Config: s.Config, Since: &start, Until: &end, Limit: 100})
	if err != nil {
		return 0, err
	}
	eligible := []collector.Item{}
	for _, item := range page.Items {
		if collector.PublicURL(item.URL) != nil {
			continue
		}
		if item.Published == nil || item.Published.Before(start) || !item.Published.Before(end) {
			continue
		}
		eligible = append(eligible, item)
	}
	ids, err := w.ingestPage(ctx, r, s.Source, eligible, "backfill", r.ID)
	if err != nil {
		return 0, err
	}
	processed := 0
	var firstErr error
	for i, item := range eligible {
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
	if firstErr != nil {
		return processed, firstErr
	}
	return processed, nil
}

func (w *Worker) analyze(ctx context.Context, r Run, id string, item collector.Item, topic any) error {
	conn, err := w.DB.Conn(ctx)
	if err != nil {
		return errors.New("analysis_lock_unavailable")
	}
	defer conn.Close()
	var locked bool
	if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock(hashtextextended($1,1))`, id).Scan(&locked); err != nil || !locked {
		return errors.New("analysis_busy")
	}
	defer func() {
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = conn.ExecContext(c, `SELECT pg_advisory_unlock(hashtextextended($1,1))`, id)
	}()
	var merged sql.NullString
	if err := w.DB.QueryRowContext(ctx, `SELECT merged_into::text FROM article WHERE id=$1`, id).Scan(&merged); err == nil && merged.Valid {
		return nil
	}
	var visibility string
	if err := w.DB.QueryRowContext(ctx, `SELECT visibility FROM topic_article WHERE topic_id=$1 AND article_id=$2`, r.Topic, id).Scan(&visibility); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return errors.New("analysis_lookup_failed")
	}
	if visibility != "pending" {
		return nil
	}
	var raw []byte
	var version sql.NullString
	if err := w.DB.QueryRowContext(ctx, `SELECT analysis,analysis_version FROM article WHERE id=$1`, id).Scan(&raw, &version); err != nil {
		return errors.New("analysis_lookup_failed")
	}
	cacheVersion := w.Gateway.Model + "/analysis.v1"
	if len(raw) == 0 || version.String != cacheVersion || model.ValidateAnalysis(raw) != nil {
		text := strings.TrimSpace(item.Text)
		if text == "" {
			return errors.New("no_evidence: 条目没有摘要，保留元数据等待后续采集")
		}
		runes := []rune(text)
		if len(runes) > 12000 {
			text = string(runes[:12000])
		}
		raw, err = w.Gateway.Call(ctx, r.ID, "shared", "standard_analysis", model.AnalysisPrompt, map[string]any{"title": item.Title, "fragments": []any{map[string]any{"id": 1, "text": text}}}, model.ValidateAnalysis)
		if err != nil {
			return err
		}
		var a model.Analysis
		_ = json.Unmarshal(raw, &a)
		tx, err := w.DB.BeginTx(ctx, nil)
		if err != nil {
			return errors.New("analysis_save_failed")
		}
		if err := Fence(ctx, tx, r); err != nil {
			tx.Rollback()
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE article SET title_zh=$1,summary_zh=$2,analysis=$3,analysis_version=$4 WHERE id=$5`, a.Title, a.Summary, string(raw), cacheVersion, id)
		if err != nil {
			tx.Rollback()
			return errors.New("analysis_save_failed")
		}
		if err := tx.Commit(); err != nil {
			return errors.New("analysis_save_failed")
		}
	}
	var analysis model.Analysis
	_ = json.Unmarshal(raw, &analysis)
	outcome, eventErr := w.associateEvent(ctx, r, id, analysis)
	if eventErr != nil {
		return eventErr
	}
	relevanceRaw, err := w.Gateway.Call(ctx, r.ID, "topic/"+r.Topic, "relevance", model.RelevancePrompt, map[string]any{"topic": topic, "title": item.Title, "summary": analysis.Summary}, model.ValidateRelevance)
	if err != nil {
		return err
	}
	var relevance model.Relevance
	_ = json.Unmarshal(relevanceRaw, &relevance)
	info, _ := topic.(topicInfo)
	weights := ranking.WeightsFromTopicConfig(info.Config)
	resolution, err := personal.Resolve(ctx, w.DB, r.Topic)
	if err != nil {
		return errors.New("preference_lookup_failed")
	}
	sourceRows, err := w.DB.QueryContext(ctx, `SELECT DISTINCT source_id::text FROM occurrence WHERE article_id=$1`, id)
	if err != nil {
		return errors.New("ranking_lookup_failed")
	}
	sources := []string{}
	for sourceRows.Next() {
		var sourceID string
		if err := sourceRows.Scan(&sourceID); err != nil {
			sourceRows.Close()
			return errors.New("ranking_lookup_failed")
		}
		sources = append(sources, sourceID)
	}
	if err := sourceRows.Err(); err != nil {
		sourceRows.Close()
		return errors.New("ranking_lookup_failed")
	}
	sourceRows.Close()
	features := ranking.ExtractFeatures(analysis.Labels, analysis.Summary, sources)
	interest := ranking.Interest(resolution.Values.Ranking(), features)
	freshness := ranking.Freshness(item.Published, analysis.Labels, time.Now())
	ranked, ok := ranking.Compute(ranking.Input{
		Relevance: relevance.Score, Interest: interest, Importance: analysis.Importance,
		Quality: analysis.Quality, Novelty: outcome.Novelty, Freshness: freshness, Weights: weights,
	})
	if !ok {
		return errors.New("ranking_no_valid_dimensions")
	}
	scores := map[string]any{}
	for _, dim := range ranking.Dimensions {
		if v := ranked.Scores[dim]; v != nil {
			scores[dim] = *v
		} else {
			scores[dim] = nil
		}
	}
	detail := map[string]any{
		"weights": weights, "weight_version": ranked.WeightVersion, "contributions": ranked.Contributions,
		"missing": ranked.Missing, "relevance_reason": relevance.Reason, "fallback": ranked.Fallback,
		"event_id": outcome.EventID, "event_role": outcome.Role, "event_delta": outcome.Delta,
	}
	if outcome.Novelty != nil {
		detail["novelty_score"] = *outcome.Novelty
		detail["novelty_note"] = "事件关联：" + outcome.Role
	} else {
		detail["novelty_note"] = "事件比较不可用，新颖性暂缺"
	}
	if ranked.Fallback {
		detail["fallback_reason"] = ranked.Explanation
	}
	scoresRaw, _ := json.Marshal(scores)
	detailRaw, _ := json.Marshal(detail)
	visibility = "visible"
	var filterReason any
	if *relevance.Score < 20 && *relevance.Confidence >= 0.9 {
		visibility = "filtered"
		filterReason = relevance.Reason
	}
	tx, err := w.DB.BeginTx(ctx, nil)
	if err != nil {
		return errors.New("ranking_save_failed")
	}
	defer tx.Rollback()
	if err := Fence(ctx, tx, r); err != nil {
		return err
	}
	explanation := relevance.Reason
	if explanation == "" {
		explanation = ranked.Explanation
	}
	_, err = tx.ExecContext(ctx, `UPDATE topic_article SET visibility=$1,filter_reason=$2,rank_score=$3,scores=$4,score_detail=$5,explanation=$6,score_version=$7,first_ready_at=CASE WHEN $1='visible' THEN coalesce(first_ready_at,now()) ELSE first_ready_at END WHERE topic_id=$8 AND article_id=$9`, visibility, filterReason, ranked.Score, string(scoresRaw), string(detailRaw), explanation, cacheVersion+"/ranking."+ranked.WeightVersion, r.Topic, id)
	if err != nil {
		return errors.New("ranking_save_failed")
	}
	if err := tx.Commit(); err != nil {
		return errors.New("ranking_save_failed")
	}
	if outcome.Role == "duplicate" && outcome.CanonicalID != "" {
		return w.mergeDuplicate(ctx, r, id, outcome.CanonicalID)
	}
	return nil
}
