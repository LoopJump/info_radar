package app

import (
	"context"
	"database/sql"
	"errors"
	"info-radar/internal/personal"
	"net/http"
	"sort"
)

type preferenceView struct {
	Scope     string             `json:"scope"`
	TopicID   string             `json:"topic_id"`
	Explicit  *personal.Version  `json:"explicit"`
	Learned   *personal.Version  `json:"learned"`
	Effective personal.Values    `json:"effective"`
	Layers    map[string]string  `json:"layers"`
	History   []personal.Version `json:"history"`
	ResetAt   map[string]any     `json:"reset_at"`
}

func loadPreferenceView(ctx context.Context, q personal.DBTX, topicID string) (preferenceView, error) {
	scope := personal.Scope(topicID)
	explicit, err := personal.GetActive(ctx, q, scope, personal.KindExplicit)
	if err != nil {
		return preferenceView{}, err
	}
	learned, err := personal.GetActive(ctx, q, scope, personal.KindLearned)
	if err != nil {
		return preferenceView{}, err
	}
	resolution, err := personal.Resolve(ctx, q, topicID)
	if err != nil {
		return preferenceView{}, err
	}
	explicitHistory, err := personal.ListVersions(ctx, q, scope, personal.KindExplicit)
	if err != nil {
		return preferenceView{}, err
	}
	learnedHistory, err := personal.ListVersions(ctx, q, scope, personal.KindLearned)
	if err != nil {
		return preferenceView{}, err
	}
	history := append(explicitHistory, learnedHistory...)
	sort.SliceStable(history, func(i, j int) bool {
		return history[i].CreatedAt.After(history[j].CreatedAt)
	})
	resetExplicit, err := personal.ResetAt(ctx, q, scope, personal.KindExplicit)
	if err != nil {
		return preferenceView{}, err
	}
	resetLearned, err := personal.ResetAt(ctx, q, scope, personal.KindLearned)
	if err != nil {
		return preferenceView{}, err
	}
	resetMap := map[string]any{"explicit": nil, "learned": nil}
	if !resetExplicit.IsZero() {
		resetMap["explicit"] = resetExplicit
	}
	if !resetLearned.IsZero() {
		resetMap["learned"] = resetLearned
	}
	return preferenceView{
		Scope: scope, TopicID: topicID, Explicit: explicit, Learned: learned,
		Effective: resolution.Values, Layers: resolution.Layers, History: history, ResetAt: resetMap,
	}, nil
}

func (s *Server) checkTopicExists(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, topicID string) error {
	if topicID == "" {
		return nil
	}
	var exists bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM topic WHERE id=$1)`, topicID).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return fail(404, "主题不存在")
	}
	return nil
}

func (s *Server) getPreferences(w http.ResponseWriter, r *http.Request) error {
	topic := r.URL.Query().Get("topic_id")
	if topic != "" && !validID(topic) {
		return fail(422, "主题 ID 无效")
	}
	if err := s.checkTopicExists(r.Context(), s.DB, topic); err != nil {
		return err
	}
	view, err := loadPreferenceView(r.Context(), s.DB, topic)
	if err != nil {
		return err
	}
	write(w, 200, view)
	return nil
}

func (s *Server) patchPreferences(w http.ResponseWriter, r *http.Request) error {
	expected, err := rev(r)
	if err != nil {
		return err
	}
	var in struct {
		TopicID string          `json:"topic_id"`
		Values  personal.Values `json:"values"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	if in.TopicID != "" && !validID(in.TopicID) {
		return fail(422, "主题 ID 无效")
	}
	if err := personal.ValidateValues(in.Values); err != nil {
		return fail(422, "偏好值无效")
	}
	return s.mutate(w, r, in, 200, func(tx *sql.Tx) (any, error) {
		ctx := r.Context()
		if err := s.checkTopicExists(ctx, tx, in.TopicID); err != nil {
			return nil, err
		}
		scope := personal.Scope(in.TopicID)
		if _, err := personal.SaveExplicit(ctx, tx, scope, in.Values, int(expected)); err != nil {
			if errors.Is(err, personal.ErrConflict) {
				return nil, fail(412, "画像已更新，请刷新后重试")
			}
			return nil, err
		}
		if err := personal.RescoreAll(ctx, tx); err != nil {
			return nil, err
		}
		return loadPreferenceView(ctx, tx, in.TopicID)
	})
}

func (s *Server) rebuildPreferences(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		TopicID string `json:"topic_id"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	if in.TopicID != "" && !validID(in.TopicID) {
		return fail(422, "主题 ID 无效")
	}
	return s.mutate(w, r, in, 200, func(tx *sql.Tx) (any, error) {
		ctx := r.Context()
		if err := s.checkTopicExists(ctx, tx, in.TopicID); err != nil {
			return nil, err
		}
		scope := personal.Scope(in.TopicID)
		if scope != personal.GlobalScope {
			if _, err := personal.RebuildLearned(ctx, tx, scope, false); err != nil {
				return nil, err
			}
		}
		if _, err := personal.RebuildLearned(ctx, tx, personal.GlobalScope, false); err != nil {
			return nil, err
		}
		if err := personal.RescoreAll(ctx, tx); err != nil {
			return nil, err
		}
		return loadPreferenceView(ctx, tx, in.TopicID)
	})
}

func (s *Server) resetPreferences(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		TopicID string `json:"topic_id"`
		Kind    string `json:"kind"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	if in.TopicID != "" && !validID(in.TopicID) {
		return fail(422, "主题 ID 无效")
	}
	if in.Kind != personal.KindExplicit && in.Kind != personal.KindLearned {
		return fail(422, "请选择要重置的画像层")
	}
	return s.mutate(w, r, in, 200, func(tx *sql.Tx) (any, error) {
		ctx := r.Context()
		if err := s.checkTopicExists(ctx, tx, in.TopicID); err != nil {
			return nil, err
		}
		scope := personal.Scope(in.TopicID)
		if in.Kind == personal.KindExplicit {
			if _, err := personal.ResetExplicit(ctx, tx, scope); err != nil {
				return nil, err
			}
		} else {
			if _, err := personal.ResetLearned(ctx, tx, scope); err != nil {
				return nil, err
			}
		}
		if err := personal.RescoreAll(ctx, tx); err != nil {
			return nil, err
		}
		return loadPreferenceView(ctx, tx, in.TopicID)
	})
}

func (s *Server) rollbackPreferences(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		TopicID string `json:"topic_id"`
		Kind    string `json:"kind"`
		Version int    `json:"version"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	if in.TopicID != "" && !validID(in.TopicID) {
		return fail(422, "主题 ID 无效")
	}
	if in.Kind != personal.KindExplicit && in.Kind != personal.KindLearned {
		return fail(422, "画像层无效")
	}
	if in.Version <= 0 {
		return fail(422, "画像版本无效")
	}
	return s.mutate(w, r, in, 200, func(tx *sql.Tx) (any, error) {
		ctx := r.Context()
		if err := s.checkTopicExists(ctx, tx, in.TopicID); err != nil {
			return nil, err
		}
		scope := personal.Scope(in.TopicID)
		if _, err := personal.Rollback(ctx, tx, scope, in.Kind, in.Version); err != nil {
			if errors.Is(err, personal.ErrNotFound) {
				return nil, fail(404, "画像版本不存在")
			}
			return nil, err
		}
		if err := personal.RescoreAll(ctx, tx); err != nil {
			return nil, err
		}
		return loadPreferenceView(ctx, tx, in.TopicID)
	})
}
