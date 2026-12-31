package app

import (
	"database/sql"
	"encoding/json"
	"errors"
	"info-radar/internal/store"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const feedSQL = `SELECT row_to_json(card) FROM (
 SELECT DISTINCT ON (a.id) a.id AS article_id,a.title_original,a.title_zh,a.summary_zh,a.canonical_url,a.published_at,a.first_seen_at,
 ta.first_ready_at,ta.origin,ta.rank_score AS score,ta.explanation,ta.scores,ta.score_version,ta.topic_id AS score_topic_id,
 a.analysis,coalesce(a.analysis->'labels','[]'::jsonb) AS labels,
 (SELECT jsonb_agg(jsonb_build_object('id',t.id,'name',t.name) ORDER BY t.id) FROM topic_article tt JOIN topic t ON t.id=tt.topic_id WHERE tt.article_id=a.id AND tt.visibility='visible') AS topics,
 (SELECT coalesce(jsonb_agg(DISTINCT jsonb_build_object('id',s.id,'url',s.canonical_url)),'[]'::jsonb) FROM occurrence o JOIN source s ON s.id=o.source_id WHERE o.article_id=a.id) AS sources,
 coalesce(rs.state,'unseen') AS state,(rs.saved_at IS NOT NULL) AS saved,coalesce(rs.revision,0) AS revision
 FROM article a JOIN topic_article ta ON ta.article_id=a.id LEFT JOIN reading_state rs ON rs.article_id=a.id
 WHERE ta.visibility='visible' AND ($1='' OR ta.topic_id::text=$1)
 AND ($2='' OR coalesce(rs.state,'unseen')=$2) AND (NOT $3 OR rs.saved_at IS NOT NULL)
 AND ($4='' OR strpos(lower(a.title_original||' '||coalesce(a.title_zh,'')||' '||coalesce(a.summary_zh,'')),lower($4))>0)
 ORDER BY a.id,ta.rank_score DESC,ta.topic_id
) card ORDER BY `

func (s *Server) feed(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	limit, err := intQuery(r, "limit", 20, 100)
	if err != nil {
		return err
	}
	topic := q.Get("topic_id")
	if topic != "" && !validID(topic) {
		return fail(422, "主题 ID 无效")
	}
	state := q.Get("state")
	if state != "" && state != "unseen" && state != "seen" && state != "read" {
		return fail(422, "阅读状态无效")
	}
	sort := q.Get("sort")
	if sort != "" && sort != "score_desc" && sort != "time_desc" {
		return fail(422, "排序无效")
	}
	saved := q.Get("saved")
	if saved != "" && saved != "true" && saved != "false" {
		return fail(422, "收藏条件无效")
	}
	cursor := q.Get("cursor")
	q.Del("cursor")
	hash := digest(q.Encode())
	var id string
	var raw []byte
	var asOf time.Time
	offset := 0
	if cursor == "" {
		order := "score DESC,published_at DESC NULLS LAST,first_ready_at DESC,article_id"
		if sort == "time_desc" {
			order = "first_ready_at DESC,article_id"
		}
		items, err := store.List(r.Context(), s.DB, feedSQL+order, topic, state, saved == "true", q.Get("q"))
		if err != nil {
			return err
		}
		b, _ := json.Marshal(items)
		if err := s.DB.QueryRowContext(r.Context(), `INSERT INTO feed_snapshot(query_hash,items) VALUES($1,$2) RETURNING id,items,as_of`, hash, string(b)).Scan(&id, &raw, &asOf); err != nil {
			return err
		}
	} else {
		parts := strings.Split(cursor, ".")
		if len(parts) != 2 || !validID(parts[0]) {
			return fail(422, "无效游标")
		}
		id = parts[0]
		offset, err = strconv.Atoi(parts[1])
		if err != nil || offset < 0 {
			return fail(422, "无效游标")
		}
		if err := s.DB.QueryRowContext(r.Context(), `SELECT items,as_of FROM feed_snapshot WHERE id=$1 AND query_hash=$2 AND expires_at>now()`, id, hash).Scan(&raw, &asOf); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fail(409, "列表快照已失效或筛选已改变，请刷新")
			}
			return err
		}
	}
	var cards []map[string]any
	if err := json.Unmarshal(raw, &cards); err != nil {
		return err
	}
	if offset > len(cards) {
		return fail(422, "游标超出范围")
	}
	end := offset + limit
	if end > len(cards) {
		end = len(cards)
	}
	page := cards[offset:end]
	for _, card := range page {
		var currentState string
		var isSaved bool
		var revision int64
		err := s.DB.QueryRowContext(r.Context(), `SELECT state,saved_at IS NOT NULL,revision FROM reading_state WHERE article_id=$1`, card["article_id"]).Scan(&currentState, &isSaved, &revision)
		if err == nil {
			card["state"] = currentState
			card["saved"] = isSaved
			card["revision"] = revision
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	var next any
	if end < len(cards) {
		next = id + "." + strconv.Itoa(end)
	}
	var pending, filtered int
	if err := s.DB.QueryRowContext(r.Context(), `SELECT count(*) FILTER(WHERE visibility='pending'),count(*) FILTER(WHERE visibility='filtered') FROM topic_article WHERE ($1='' OR topic_id::text=$1)`, topic).Scan(&pending, &filtered); err != nil {
		return err
	}
	write(w, 200, map[string]any{"items": page, "next_cursor": next, "as_of": asOf, "total": len(cards), "pending_count": pending, "filtered_count": filtered})
	return nil
}
func (s *Server) article(w http.ResponseWriter, r *http.Request, id string) error {
	var data []byte
	err := s.DB.QueryRowContext(r.Context(), `SELECT jsonb_build_object('article_id',a.id,'title_original',a.title_original,'title_zh',a.title_zh,'summary_zh',a.summary_zh,'canonical_url',a.canonical_url,'analysis',a.analysis,'state',coalesce(rs.state,'unseen'),'saved',coalesce(rs.saved_at IS NOT NULL,false),'revision',coalesce(rs.revision,0)) FROM article a LEFT JOIN reading_state rs ON rs.article_id=a.id WHERE a.id=$1 AND EXISTS(SELECT 1 FROM topic_article WHERE article_id=a.id AND visibility='visible')`, id).Scan(&data)
	if err != nil {
		return err
	}
	write(w, 200, json.RawMessage(data))
	return nil
}
func (s *Server) readState(w http.ResponseWriter, r *http.Request, id string) error {
	expected, err := rev(r)
	if err != nil {
		return err
	}
	var in struct {
		State  *string `json:"state"`
		Saved  *bool   `json:"saved"`
		Manual bool    `json:"manual"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	levels := map[string]int{"unseen": 0, "seen": 1, "read": 2}
	if in.State != nil {
		if _, ok := levels[*in.State]; !ok {
			return fail(422, "阅读状态无效")
		}
	}
	if in.State == nil && in.Saved == nil {
		return fail(422, "缺少状态更新")
	}
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var articleID string
	if err := tx.QueryRowContext(r.Context(), `SELECT id FROM article WHERE id=$1 FOR UPDATE`, id).Scan(&articleID); err != nil {
		return err
	}
	old := "unseen"
	saved := false
	revision := int64(0)
	err = tx.QueryRowContext(r.Context(), `SELECT state,saved_at IS NOT NULL,revision FROM reading_state WHERE article_id=$1`, id).Scan(&old, &saved, &revision)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if expected != revision {
		return fail(412, "阅读状态已更新，请刷新")
	}
	next := old
	if in.State != nil {
		next = *in.State
		if !in.Manual && levels[next] < levels[old] {
			next = old
		}
	}
	newSaved := saved
	if in.Saved != nil {
		newSaved = *in.Saved
	}
	_, err = tx.ExecContext(r.Context(), `INSERT INTO reading_state(article_id,state,saved_at,seen_at,read_at,revision) VALUES($1,$2,CASE WHEN $3 THEN now() END,CASE WHEN $2 IN ('seen','read') THEN now() END,CASE WHEN $2='read' THEN now() END,1) ON CONFLICT(article_id) DO UPDATE SET state=excluded.state,saved_at=CASE WHEN $3 THEN coalesce(reading_state.saved_at,now()) END,seen_at=CASE WHEN $2 IN ('seen','read') THEN coalesce(reading_state.seen_at,now()) END,read_at=CASE WHEN $2='read' THEN coalesce(reading_state.read_at,now()) END,revision=reading_state.revision+1`, id, next, newSaved)
	if err != nil {
		return err
	}
	if newSaved != saved {
		action := "save"
		if !newSaved {
			action = "unsave"
		}
		if _, err := tx.ExecContext(r.Context(), `INSERT INTO reading_event(article_id,action) VALUES($1,$2)`, id, action); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	write(w, 200, map[string]any{"article_id": id, "state": next, "saved": newSaved, "revision": revision + 1})
	return nil
}
func (s *Server) usage(w http.ResponseWriter, r *http.Request) error {
	scope := r.URL.Query().Get("scope")
	task := r.URL.Query().Get("task")
	model := r.URL.Query().Get("model")
	from := r.URL.Query().Get("from")
	to := r.URL.Query().Get("to")
	if from != "" {
		if _, e := time.Parse(time.RFC3339, from); e != nil {
			return fail(422, "from 必须为带时区时间")
		}
	}
	if to != "" {
		if _, e := time.Parse(time.RFC3339, to); e != nil {
			return fail(422, "to 必须为带时区时间")
		}
	}
	items, err := store.List(r.Context(), s.DB, `SELECT row_to_json(x) FROM (SELECT * FROM usage_call WHERE ($1='' OR scope=$1) AND ($2='' OR task=$2) AND ($3='' OR model=$3) AND (NULLIF($4,'') IS NULL OR called_at>=NULLIF($4,'')::timestamptz) AND (NULLIF($5,'') IS NULL OR called_at<NULLIF($5,'')::timestamptz) ORDER BY called_at DESC LIMIT 100) x`, scope, task, model, from, to)
	if err != nil {
		return err
	}
	groups, err := store.List(r.Context(), s.DB, `SELECT row_to_json(x) FROM (SELECT (called_at AT TIME ZONE 'Asia/Shanghai')::date AS day,scope,task,model,currency,count(*) AS calls,count(*) FILTER(WHERE tokens IS NULL) AS unknown_usage_calls,count(*) FILTER(WHERE cost IS NULL) AS unknown_cost_calls,sum((tokens->>'prompt_tokens')::bigint) AS input_tokens,sum((tokens->>'completion_tokens')::bigint) AS output_tokens,sum(cost) AS estimated_cost FROM usage_call WHERE ($1='' OR scope=$1) AND ($2='' OR task=$2) AND ($3='' OR model=$3) AND (NULLIF($4,'') IS NULL OR called_at>=NULLIF($4,'')::timestamptz) AND (NULLIF($5,'') IS NULL OR called_at<NULLIF($5,'')::timestamptz) GROUP BY 1,2,3,4,5 ORDER BY 1 DESC) x`, scope, task, model, from, to)
	if err != nil {
		return err
	}
	write(w, 200, map[string]any{"items": items, "groups": groups, "as_of": time.Now().UTC(), "next_cursor": nil, "details_limit": 100})
	return nil
}
