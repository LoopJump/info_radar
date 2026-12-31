package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"info-radar/internal/collector"
	"info-radar/internal/model"
	"info-radar/internal/personal"
	"strings"
)

func (w *Worker) deepAnalysis(ctx context.Context, r Run) (any, error) {
	var params struct {
		ArticleID string `json:"article_id"`
		TopicID   string `json:"topic_id"`
	}
	if json.Unmarshal(r.Params, &params) != nil || params.ArticleID == "" {
		return nil, errors.New("invalid_task")
	}
	var canonicalURL, titleOriginal, titleZh, summary string
	err := w.DB.QueryRowContext(ctx, `SELECT a.canonical_url,a.title_original,coalesce(a.title_zh,''),coalesce(a.summary_zh,'') FROM article a WHERE a.id=$1`, params.ArticleID).Scan(&canonicalURL, &titleOriginal, &titleZh, &summary)
	if err != nil {
		return nil, errors.New("article_unavailable")
	}
	scope := personal.Scope(params.TopicID)
	title, text, fetchErr := w.collectorEngine().FetchArticle(ctx, canonicalURL)
	if fetchErr != nil {
		var existing []byte
		var rowID string
		err := w.DB.QueryRowContext(ctx, `SELECT id::text,result FROM deep_analysis WHERE article_id=$1 AND status='succeeded' ORDER BY created_at DESC LIMIT 1`, params.ArticleID).Scan(&rowID, &existing)
		if err == nil && len(existing) > 0 {
			limitation := "原文暂时不可用，沿用已有分析"
			_, _ = w.DB.ExecContext(ctx, `UPDATE deep_analysis SET limitation=$1,updated_at=now() WHERE id=$2`, limitation, rowID)
			var result any
			_ = json.Unmarshal(existing, &result)
			return map[string]any{"analysis": result, "limitation": limitation, "reused": true}, nil
		}
		_, _ = w.DB.ExecContext(ctx, `INSERT INTO deep_analysis(article_id,input_fingerprint,model,template_version,scope,status,error) VALUES($1,'unavailable',$2,'deep.v1',$3,'unavailable','original_unavailable')`, params.ArticleID, w.Gateway.Model, scope)
		return nil, errors.New("original_unavailable: 无法重新获取原文，请稍后重试")
	}
	if strings.TrimSpace(title) == "" {
		title = titleZh
	}
	if strings.TrimSpace(title) == "" {
		title = titleOriginal
	}
	fingerprint := collector.Fingerprint(title, text)
	var cached []byte
	var cachedLimitation sql.NullString
	err = w.DB.QueryRowContext(ctx, `SELECT result,limitation FROM deep_analysis WHERE article_id=$1 AND input_fingerprint=$2 AND model=$3 AND template_version='deep.v1' AND status='succeeded'`, params.ArticleID, fingerprint, w.Gateway.Model).Scan(&cached, &cachedLimitation)
	if err == nil && len(cached) > 0 {
		var result any
		_ = json.Unmarshal(cached, &result)
		out := map[string]any{"analysis": result, "reused": true}
		if cachedLimitation.Valid && cachedLimitation.String != "" {
			out["limitation"] = cachedLimitation.String
		}
		return out, nil
	}
	runes := []rune(text)
	if len(runes) > 12000 {
		text = string(runes[:12000])
	}
	runes = []rune(text)
	fragments := []map[string]any{}
	allowed := map[int]bool{}
	for i, start := 0, 0; start < len(runes) && i < 3; i, start = i+1, start+4000 {
		end := start + 4000
		if end > len(runes) {
			end = len(runes)
		}
		id := i + 1
		fragments = append(fragments, map[string]any{"id": id, "text": string(runes[start:end])})
		allowed[id] = true
	}
	raw, callErr := w.Gateway.Call(ctx, r.ID, scope, "deep_analysis", model.DeepAnalysisPrompt, map[string]any{
		"title": title, "summary": summary, "fragments": fragments,
	}, func(raw json.RawMessage) error { return model.ValidateDeepAnalysis(raw, allowed) })
	if callErr != nil {
		_, _ = w.DB.ExecContext(ctx, `INSERT INTO deep_analysis(article_id,input_fingerprint,model,template_version,scope,status,error) VALUES($1,$2,$3,'deep.v1',$4,'failed',$5)`, params.ArticleID, fingerprint, w.Gateway.Model, scope, callErr.Error())
		return nil, callErr
	}
	tx, err := w.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, errors.New("deep_analysis_save_failed")
	}
	defer tx.Rollback()
	if err := Fence(ctx, tx, r); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO deep_analysis(article_id,input_fingerprint,model,template_version,scope,status,result,updated_at) VALUES($1,$2,$3,'deep.v1',$4,'succeeded',$5,now()) ON CONFLICT (article_id,input_fingerprint,model,template_version) WHERE status='succeeded' DO UPDATE SET result=excluded.result,limitation=NULL,updated_at=now()`, params.ArticleID, fingerprint, w.Gateway.Model, scope, string(raw)); err != nil {
		return nil, errors.New("deep_analysis_save_failed")
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO reading_event(article_id,action) VALUES($1,'deep_analysis')`, params.ArticleID); err != nil {
		return nil, errors.New("deep_analysis_save_failed")
	}
	if err := personal.RefreshAfterSignal(ctx, tx, scope); err != nil {
		return nil, errors.New("preference_refresh_failed")
	}
	if err := tx.Commit(); err != nil {
		return nil, errors.New("deep_analysis_save_failed")
	}
	var result any
	_ = json.Unmarshal(raw, &result)
	return map[string]any{"analysis": result, "reused": false}, nil
}
