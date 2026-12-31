package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/lib/pq"
	"info-radar/internal/collector"
	"info-radar/internal/model"
	"strings"
	"time"
)

type subscription struct {
	ID, Source, URL string
	Days            int
	Created         time.Time
	Initialized     bool
	Baseline        []string
	Checkpoint      struct {
		ETag     string `json:"etag"`
		Modified string `json:"modified"`
		Count    int    `json:"count"`
	}
}

func (w *Worker) collect(ctx context.Context, r Run) (any, error) {
	var params struct {
		Subscription string `json:"subscription_id"`
	}
	if json.Unmarshal(r.Params, &params) != nil {
		return nil, errors.New("invalid_task")
	}
	rows, err := w.DB.QueryContext(ctx, `SELECT ts.id,ts.source_id,s.canonical_url,ts.initial_days,ts.created_at,ts.initialized,ts.baseline_keys,coalesce(ts.checkpoint,'{}') FROM topic_source ts JOIN source s ON s.id=ts.source_id JOIN topic t ON t.id=ts.topic_id WHERE ts.topic_id=$1 AND ts.enabled AND t.enabled AND ($2='' OR ts.id::text=$2) ORDER BY ts.id`, r.Topic, params.Subscription)
	if err != nil {
		return nil, errors.New("subscriptions_unavailable")
	}
	subs := []subscription{}
	for rows.Next() {
		var s subscription
		var baseline, checkpoint []byte
		if err := rows.Scan(&s.ID, &s.Source, &s.URL, &s.Days, &s.Created, &s.Initialized, &baseline, &checkpoint); err != nil {
			rows.Close()
			return nil, errors.New("subscriptions_unavailable")
		}
		_ = json.Unmarshal(baseline, &s.Baseline)
		_ = json.Unmarshal(checkpoint, &s.Checkpoint)
		subs = append(subs, s)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, errors.New("subscriptions_unavailable")
	}
	var topic struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Config      json.RawMessage `json:"config"`
	}
	if err := w.DB.QueryRowContext(ctx, `SELECT name,description,config FROM topic WHERE id=$1`, r.Topic).Scan(&topic.Name, &topic.Description, &topic.Config); err != nil {
		return nil, errors.New("topic_unavailable")
	}
	failed, totalReady := 0, 0
	canRetry := false
	var retryDelay time.Duration
	for _, s := range subs {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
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
		tx, err := w.DB.BeginTx(ctx, nil)
		if err != nil {
			return nil, errors.New("step_save_failed")
		}
		if err := Fence(ctx, tx, r); err != nil {
			tx.Rollback()
			return nil, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO run_step(run_id,source_id,status,count,error_code) VALUES($1,$2,$3,$4,$5)`, r.ID, s.Source, status, ready, errorCode)
		if err == nil {
			_, err = tx.ExecContext(ctx, `UPDATE topic_source SET last_error=$1 WHERE id=$2`, errorCode, s.ID)
		}
		if err != nil {
			tx.Rollback()
			return nil, errors.New("step_save_failed")
		}
		if err := tx.Commit(); err != nil {
			return nil, errors.New("step_save_failed")
		}
	}
	result := map[string]any{"sources": len(subs), "succeeded_sources": len(subs) - failed, "failed_sources": failed, "processed": totalReady, "coverage_note": "RSS/Atom 仅覆盖当前来源可提供的条目；没有正文证据的条目保持待处理"}
	if failed > 0 {
		return result, &partialError{Failed: failed, Total: len(subs), Retry: canRetry, Delay: retryDelay}
	}
	return result, nil
}
func (w *Worker) source(ctx context.Context, r Run, s subscription, topic any) (int, error) {
	etag, modified := s.Checkpoint.ETag, s.Checkpoint.Modified
	var pending bool
	if err := w.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM topic_article ta JOIN occurrence o ON o.article_id=ta.article_id WHERE ta.topic_id=$1 AND o.source_id=$2 AND ta.visibility='pending')`, r.Topic, s.Source).Scan(&pending); err != nil {
		return 0, errors.New("pending_lookup_failed")
	}
	if pending {
		etag = ""
		modified = ""
	}
	page, err := w.RSS.Fetch(ctx, s.URL, etag, modified)
	if err != nil {
		return 0, err
	}
	if page.NotModified {
		return 0, w.checkpoint(ctx, r, s, s.Checkpoint.ETag, s.Checkpoint.Modified, s.Checkpoint.Count)
	}
	if len(page.Items) == 0 && s.Checkpoint.Count > 0 {
		return 0, errors.New("source_unexpected_empty")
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
	// Register metadata before external calls. Cursor is advanced only after all eligible items are handled.
	tx, err := w.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, errors.New("ingest_begin_failed")
	}
	defer tx.Rollback()
	if err := Fence(ctx, tx, r); err != nil {
		return 0, err
	}
	ids := make([]string, len(eligible))
	for i, item := range eligible {
		var id string
		err := tx.QueryRowContext(ctx, `SELECT article_id FROM occurrence WHERE source_id=$1 AND external_key=$2`, s.Source, item.Key).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			err = tx.QueryRowContext(ctx, `INSERT INTO article(canonical_url,title_original,authors,published_at) VALUES($1,$2,$3,$4) ON CONFLICT(canonical_url) DO UPDATE SET canonical_url=excluded.canonical_url RETURNING id`, item.URL, item.Title, pq.Array(item.Authors), item.Published).Scan(&id)
		}
		if err != nil {
			return 0, errors.New("article_save_failed")
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO occurrence(article_id,source_id,external_key,original_url,run_id) VALUES($1,$2,$3,$4,$5) ON CONFLICT(source_id,external_key) DO NOTHING`, id, s.Source, item.Key, item.URL, r.ID); err != nil {
			return 0, errors.New("occurrence_save_failed")
		}
		// A concurrent subscription can have committed the source key first; use its authoritative article.
		if err := tx.QueryRowContext(ctx, `SELECT article_id FROM occurrence WHERE source_id=$1 AND external_key=$2`, s.Source, item.Key).Scan(&id); err != nil {
			return 0, errors.New("occurrence_lookup_failed")
		}
		origin := "subscription"
		if !s.Initialized && s.Days > 0 {
			origin = "backfill"
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO topic_article(topic_id,article_id,origin) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, r.Topic, id, origin); err != nil {
			return 0, errors.New("association_save_failed")
		}
		ids[i] = id
	}
	if err := tx.Commit(); err != nil {
		return 0, errors.New("ingest_commit_failed")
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
	return processed, w.checkpoint(ctx, r, s, page.ETag, page.Modified, len(page.Items))
}
func (w *Worker) checkpoint(ctx context.Context, r Run, s subscription, etag, modified string, count int) error {
	tx, err := w.DB.BeginTx(ctx, nil)
	if err != nil {
		return errors.New("checkpoint_begin_failed")
	}
	defer tx.Rollback()
	if err := Fence(ctx, tx, r); err != nil {
		return err
	}
	b, _ := json.Marshal(map[string]any{"etag": etag, "modified": modified, "count": count})
	if _, err := tx.ExecContext(ctx, `UPDATE topic_source SET checkpoint=$1,initialized=true,last_success_at=now(),last_error=NULL WHERE id=$2`, string(b), s.ID); err != nil {
		return errors.New("checkpoint_save_failed")
	}
	return tx.Commit()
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
	var visibility string
	if err := w.DB.QueryRowContext(ctx, `SELECT visibility FROM topic_article WHERE topic_id=$1 AND article_id=$2`, r.Topic, id).Scan(&visibility); err != nil {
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
			return errors.New("no_evidence: RSS 条目没有摘要，保留元数据等待后续采集")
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
	relevanceRaw, err := w.Gateway.Call(ctx, r.ID, "topic/"+r.Topic, "relevance", model.RelevancePrompt, map[string]any{"topic": topic, "title": item.Title, "summary": analysis.Summary}, model.ValidateRelevance)
	if err != nil {
		return err
	}
	var relevance model.Relevance
	_ = json.Unmarshal(relevanceRaw, &relevance)
	score, scores := model.Rank(analysis, relevance, item.Published, time.Now())
	scoresRaw, _ := json.Marshal(scores)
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
	_, err = tx.ExecContext(ctx, `UPDATE topic_article SET visibility=$1,filter_reason=$2,rank_score=$3,scores=$4,explanation=$5,score_version=$6,first_ready_at=CASE WHEN $1='visible' THEN coalesce(first_ready_at,now()) ELSE first_ready_at END WHERE topic_id=$7 AND article_id=$8`, visibility, filterReason, score, string(scoresRaw), relevance.Reason, cacheVersion+"/ranking.v1", r.Topic, id)
	if err != nil {
		return errors.New("ranking_save_failed")
	}
	return tx.Commit()
}
