package app

import (
	"database/sql"
	"encoding/json"
	"errors"
	"info-radar/internal/personal"
	"net/http"
)

var feedbackReasons = map[string]bool{"": true, "too_shallow": true, "disliked_source": true, "duplicate": true, "known": true, "irrelevant": true, "other": true}

func (s *Server) createFeedback(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		ArticleID     string `json:"article_id"`
		Action        string `json:"action"`
		Reason        string `json:"reason"`
		TopicID       string `json:"topic_id"`
		ClientEventID string `json:"client_event_id"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	if !validID(in.ArticleID) {
		return fail(422, "文章 ID 无效")
	}
	if in.Action != "like" && in.Action != "dislike" {
		return fail(422, "反馈动作无效")
	}
	if !feedbackReasons[in.Reason] {
		return fail(422, "反馈原因无效")
	}
	if in.TopicID != "" && !validID(in.TopicID) {
		return fail(422, "主题 ID 无效")
	}
	if in.ClientEventID == "" {
		in.ClientEventID = token()
	}
	if len(in.ClientEventID) > 200 {
		return fail(422, "客户端事件 ID 过长")
	}
	scope := personal.Scope(in.TopicID)
	return s.mutate(w, r, in, 200, func(tx *sql.Tx) (any, error) {
		ctx := r.Context()
		var merged sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT merged_into::text FROM article WHERE id=$1 FOR UPDATE`, in.ArticleID).Scan(&merged); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, fail(404, "文章不存在")
			}
			return nil, err
		}
		articleID := in.ArticleID
		if merged.Valid {
			articleID = merged.String
		}
		if in.TopicID != "" {
			var belongs bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM topic_article WHERE topic_id=$1 AND article_id=$2)`, in.TopicID, articleID).Scan(&belongs); err != nil {
				return nil, err
			}
			if !belongs {
				return nil, fail(422, "文章不属于该主题")
			}
		}
		var existingID, existingArticle, existingScope, existingAction, existingReason string
		var existingRevokes sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT id::text,article_id::text,scope,action,reason,revokes_id::text FROM feedback WHERE client_event_id=$1`, in.ClientEventID).Scan(&existingID, &existingArticle, &existingScope, &existingAction, &existingReason, &existingRevokes)
		if err == nil {
			out := map[string]any{"id": existingID, "article_id": existingArticle, "scope": existingScope, "action": existingAction, "reason": existingReason}
			if existingRevokes.Valid {
				out["revoked_id"] = existingRevokes.String
			}
			return out, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		var activeID sql.NullString
		err = tx.QueryRowContext(ctx, `SELECT f.id::text FROM feedback f WHERE f.article_id=$1 AND f.scope=$2 AND f.action IN ('like','dislike') AND NOT EXISTS (SELECT 1 FROM feedback r WHERE r.action='revoke' AND r.revokes_id=f.id) ORDER BY f.occurred_at DESC LIMIT 1 FOR UPDATE`, articleID, scope).Scan(&activeID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		var revoked any
		if activeID.Valid {
			if _, err := tx.ExecContext(ctx, `INSERT INTO feedback(article_id,scope,action,reason,revokes_id,client_event_id) VALUES($1,$2,'revoke','',$3,$4)`, articleID, scope, activeID.String, "auto:"+token()); err != nil {
				return nil, err
			}
			revoked = activeID.String
		}
		var id string
		if err := tx.QueryRowContext(ctx, `INSERT INTO feedback(article_id,scope,action,reason,client_event_id) VALUES($1,$2,$3,$4,$5) RETURNING id::text`, articleID, scope, in.Action, in.Reason, in.ClientEventID).Scan(&id); err != nil {
			return nil, err
		}
		if err := personal.RefreshAfterSignal(ctx, tx, scope); err != nil {
			return nil, err
		}
		out := map[string]any{"id": id, "article_id": articleID, "scope": scope, "action": in.Action, "reason": in.Reason}
		if revoked != nil {
			out["revoked_id"] = revoked
		}
		return out, nil
	})
}

func (s *Server) revokeFeedback(w http.ResponseWriter, r *http.Request, id string) error {
	if !validID(id) {
		return fail(422, "反馈 ID 无效")
	}
	var in struct {
		ClientEventID string `json:"client_event_id"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	if in.ClientEventID == "" {
		in.ClientEventID = token()
	}
	if len(in.ClientEventID) > 200 {
		return fail(422, "客户端事件 ID 过长")
	}
	return s.mutate(w, r, in, 200, func(tx *sql.Tx) (any, error) {
		ctx := r.Context()
		var existingID, existingArticle, existingScope, existingAction string
		var existingRevokes sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT id::text,article_id::text,scope,action,revokes_id::text FROM feedback WHERE client_event_id=$1`, in.ClientEventID).Scan(&existingID, &existingArticle, &existingScope, &existingAction, &existingRevokes)
		if err == nil {
			out := map[string]any{"id": existingID, "article_id": existingArticle, "scope": existingScope, "action": existingAction}
			if existingRevokes.Valid {
				out["revoked_id"] = existingRevokes.String
			}
			return out, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		var articleID, scope, action string
		err = tx.QueryRowContext(ctx, `SELECT article_id::text,scope,action FROM feedback WHERE id=$1 FOR UPDATE`, id).Scan(&articleID, &scope, &action)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, fail(404, "反馈不存在")
			}
			return nil, err
		}
		if action == "revoke" {
			return nil, fail(422, "不能撤销撤销操作")
		}
		var revoked bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM feedback WHERE action='revoke' AND revokes_id=$1)`, id).Scan(&revoked); err != nil {
			return nil, err
		}
		if revoked {
			return nil, fail(409, "反馈已撤销")
		}
		var revokeID string
		if err := tx.QueryRowContext(ctx, `INSERT INTO feedback(article_id,scope,action,reason,revokes_id,client_event_id) VALUES($1,$2,'revoke','',$3,$4) RETURNING id::text`, articleID, scope, id, in.ClientEventID).Scan(&revokeID); err != nil {
			return nil, err
		}
		if err := personal.RefreshAfterSignal(ctx, tx, scope); err != nil {
			return nil, err
		}
		return map[string]any{"id": revokeID, "revoked_id": id, "article_id": articleID, "scope": scope, "action": "revoke"}, nil
	})
}

func (s *Server) requestDeepAnalysis(w http.ResponseWriter, r *http.Request, id string) error {
	if !validID(id) {
		return fail(422, "文章 ID 无效")
	}
	var in struct {
		TopicID string `json:"topic_id"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	if in.TopicID != "" && !validID(in.TopicID) {
		return fail(422, "主题 ID 无效")
	}
	return s.mutate(w, r, in, 202, func(tx *sql.Tx) (any, error) {
		ctx := r.Context()
		var merged sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT merged_into::text FROM article WHERE id=$1`, id).Scan(&merged); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, fail(404, "文章不存在")
			}
			return nil, err
		}
		articleID := id
		if merged.Valid {
			articleID = merged.String
		}
		if in.TopicID != "" {
			var belongs bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM topic_article WHERE topic_id=$1 AND article_id=$2)`, in.TopicID, articleID).Scan(&belongs); err != nil {
				return nil, err
			}
			if !belongs {
				return nil, fail(422, "文章不属于该主题")
			}
		}
		params := map[string]any{"article_id": articleID}
		if in.TopicID != "" {
			params["topic_id"] = in.TopicID
		}
		raw, _ := json.Marshal(params)
		var topic any
		if in.TopicID != "" {
			topic = in.TopicID
		}
		var runID string
		if err := tx.QueryRowContext(ctx, `INSERT INTO run(topic_id,kind,params) VALUES($1,'deep_analysis',$2) RETURNING id::text`, topic, string(raw)).Scan(&runID); err != nil {
			return nil, err
		}
		return map[string]any{"run_id": runID, "status": "queued"}, nil
	})
}
