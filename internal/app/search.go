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

func (s *Server) search(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	limit, err := intQuery(r, "limit", 20, 100)
	if err != nil {
		return err
	}
	topic := q.Get("topic_id")
	if topic != "" && !validID(topic) {
		return fail(422, "主题 ID 无效")
	}
	sourceID := q.Get("source_id")
	if sourceID != "" && !validID(sourceID) {
		return fail(422, "来源 ID 无效")
	}
	state := q.Get("state")
	if state != "" && state != "unseen" && state != "seen" && state != "read" {
		return fail(422, "阅读状态无效")
	}
	saved := q.Get("saved")
	if saved != "" && saved != "true" && saved != "false" {
		return fail(422, "收藏条件无效")
	}
	liked := q.Get("liked")
	if liked != "" && liked != "true" && liked != "false" {
		return fail(422, "liked 参数无效")
	}
	disliked := q.Get("disliked")
	if disliked != "" && disliked != "true" && disliked != "false" {
		return fail(422, "disliked 参数无效")
	}
	sort := q.Get("sort")
	if sort != "" && sort != "score_desc" && sort != "time_desc" {
		return fail(422, "排序无效")
	}
	timeField := q.Get("time_field")
	if timeField == "" {
		timeField = "published_at"
	}
	if timeField != "published_at" && timeField != "first_ready_at" {
		return fail(422, "time_field 无效")
	}
	minScore, maxScore := -1.0, 101.0
	if v := q.Get("min_score"); v != "" {
		n, err := strconv.ParseFloat(v, 64)
		if err != nil || n < 0 || n > 100 {
			return fail(422, "min_score 无效")
		}
		minScore = n
	}
	if v := q.Get("max_score"); v != "" {
		n, err := strconv.ParseFloat(v, 64)
		if err != nil || n < 0 || n > 100 {
			return fail(422, "max_score 无效")
		}
		maxScore = n
	}
	if minScore > maxScore {
		return fail(422, "评分区间无效")
	}
	var from, to *time.Time
	if v := q.Get("from"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			return fail(422, "from 必须为带时区时间")
		}
		from = &t
	}
	if v := q.Get("to"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			return fail(422, "to 必须为带时区时间")
		}
		to = &t
	}
	if from != nil && to != nil && !to.After(*from) {
		return fail(422, "时间区间无效")
	}
	cursor := q.Get("cursor")
	q.Del("cursor")
	hash := digest(q.Encode())
	var snapshotID string
	var raw []byte
	var asOf time.Time
	offset := 0
	if cursor == "" {
		args := []any{}
		conditions := []string{"ta.visibility='visible'", "a.merged_into IS NULL"}
		add := func(cond string, v any) {
			args = append(args, v)
			conditions = append(conditions, strings.Replace(cond, "?", "$"+strconv.Itoa(len(args)), 1))
		}
		if topic != "" {
			add("ta.topic_id::text=?", topic)
		}
		if q.Get("q") != "" {
			add("strpos(lower(a.title_original||' '||coalesce(a.title_zh,'')||' '||coalesce(a.summary_zh,'')||' '||coalesce(a.analysis::text,'')||' '||array_to_string(a.authors,' ')||' '||coalesce((SELECT string_agg(s2.canonical_url,' ') FROM occurrence o2 JOIN source s2 ON s2.id=o2.source_id WHERE o2.article_id=a.id),'')||' '||coalesce((SELECT e2.title||' '||e2.summary FROM event_article ea2 JOIN event e2 ON e2.id=ea2.event_id WHERE ea2.article_id=a.id),'')),lower(?))>0", q.Get("q"))
		}
		if q.Get("label") != "" {
			add("EXISTS(SELECT 1 FROM jsonb_array_elements_text(coalesce(a.analysis->'labels','[]'::jsonb)) l WHERE lower(l)=lower(?))", q.Get("label"))
		}
		if q.Get("author") != "" {
			add("EXISTS(SELECT 1 FROM unnest(a.authors) au WHERE au ILIKE '%'||?||'%')", q.Get("author"))
		}
		if sourceID != "" {
			add("EXISTS(SELECT 1 FROM occurrence o WHERE o.article_id=a.id AND o.source_id::text=?)", sourceID)
		}
		if state != "" {
			add("coalesce(rs.state,'unseen')=?", state)
		}
		if saved == "true" {
			conditions = append(conditions, "rs.saved_at IS NOT NULL")
		} else if saved == "false" {
			conditions = append(conditions, "rs.saved_at IS NULL")
		}
		feedbackCondition := func(action string) string {
			return "EXISTS(SELECT 1 FROM feedback f WHERE f.article_id=a.id AND f.action='" + action + "' AND NOT EXISTS (SELECT 1 FROM feedback r WHERE r.action='revoke' AND r.revokes_id=f.id))"
		}
		if liked == "true" {
			conditions = append(conditions, feedbackCondition("like"))
		} else if liked == "false" {
			conditions = append(conditions, "NOT "+feedbackCondition("like"))
		}
		if disliked == "true" {
			conditions = append(conditions, feedbackCondition("dislike"))
		} else if disliked == "false" {
			conditions = append(conditions, "NOT "+feedbackCondition("dislike"))
		}
		if origin := q.Get("origin"); origin != "" {
			add("ta.origin=?", origin)
		}
		if minScore >= 0 {
			add("ta.rank_score>=?", minScore)
		}
		if maxScore <= 100 {
			add("ta.rank_score<=?", maxScore)
		}
		timeCol := "a.published_at"
		if timeField == "first_ready_at" {
			timeCol = "ta.first_ready_at"
		}
		if from != nil {
			add(timeCol+">=?", *from)
		}
		if to != nil {
			add(timeCol+"<?", *to)
		}
		order := "score DESC,published_at DESC NULLS LAST,first_ready_at DESC,article_id"
		if sort == "time_desc" {
			order = "first_ready_at DESC,article_id"
		}
		query := `SELECT row_to_json(card) FROM (
 SELECT DISTINCT ON (a.id) a.id AS article_id,a.title_original,a.title_zh,a.summary_zh,a.canonical_url,a.published_at,a.first_seen_at,
 ta.first_ready_at,ta.origin,ta.rank_score AS score,ta.explanation,ta.scores,ta.score_detail,ta.score_version,ta.exploration,ta.topic_id AS score_topic_id,
 a.analysis,coalesce(a.analysis->'labels','[]'::jsonb) AS labels,
 (SELECT jsonb_agg(jsonb_build_object('id',t.id,'name',t.name) ORDER BY t.id) FROM topic_article tt JOIN topic t ON t.id=tt.topic_id WHERE tt.article_id=a.id AND tt.visibility='visible') AS topics,
 (SELECT coalesce(jsonb_agg(DISTINCT jsonb_build_object('id',s.id,'url',s.canonical_url)),'[]'::jsonb) FROM occurrence o JOIN source s ON s.id=o.source_id WHERE o.article_id=a.id) AS sources,
 coalesce(rs.state,'unseen') AS state,(rs.saved_at IS NOT NULL) AS saved,coalesce(rs.revision,0) AS revision,
 ea.event_id AS event_id,e.title AS event_title,ea.role AS event_role,ea.delta_note AS event_delta,
 coalesce((SELECT jsonb_agg(jsonb_build_object('article_id',ra.id,'title_zh',ra.title_zh,'title_original',ra.title_original,'role',rea.role,'delta_note',rea.delta_note) ORDER BY rea.created_at) FROM event_article rea JOIN article ra ON ra.id=rea.article_id WHERE rea.event_id=ea.event_id AND rea.article_id<>a.id AND rea.role<>'duplicate' AND ra.merged_into IS NULL),'[]'::jsonb) AS related,
 coalesce((SELECT jsonb_agg(jsonb_build_object('id',f.id,'scope',f.scope,'action',f.action,'reason',f.reason) ORDER BY f.occurred_at) FROM feedback f WHERE f.article_id=a.id AND f.action IN ('like','dislike') AND NOT EXISTS (SELECT 1 FROM feedback r WHERE r.action='revoke' AND r.revokes_id=f.id)),'[]'::jsonb) AS feedback
 FROM article a JOIN topic_article ta ON ta.article_id=a.id LEFT JOIN reading_state rs ON rs.article_id=a.id
 LEFT JOIN event_article ea ON ea.article_id=a.id LEFT JOIN event e ON e.id=ea.event_id
 WHERE ` + strings.Join(conditions, " AND ") + `
 ORDER BY a.id,ta.rank_score DESC,ta.topic_id
) card ORDER BY ` + order
		items, err := store.List(r.Context(), s.DB, query, args...)
		if err != nil {
			return err
		}
		b, _ := json.Marshal(items)
		if err := s.DB.QueryRowContext(r.Context(), `INSERT INTO feed_snapshot(query_hash,items) VALUES($1,$2) RETURNING id,items,as_of`, hash, string(b)).Scan(&snapshotID, &raw, &asOf); err != nil {
			return err
		}
	} else {
		parts := strings.Split(cursor, ".")
		if len(parts) != 2 || !validID(parts[0]) {
			return fail(422, "无效游标")
		}
		snapshotID = parts[0]
		offset, err = strconv.Atoi(parts[1])
		if err != nil || offset < 0 {
			return fail(422, "无效游标")
		}
		if err := s.DB.QueryRowContext(r.Context(), `SELECT items,as_of FROM feed_snapshot WHERE id=$1 AND query_hash=$2 AND expires_at>now()`, snapshotID, hash).Scan(&raw, &asOf); err != nil {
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
		next = snapshotID + "." + strconv.Itoa(end)
	}
	write(w, 200, map[string]any{"items": page, "next_cursor": next, "as_of": asOf, "total": len(cards)})
	return nil
}

func (s *Server) listFiltered(w http.ResponseWriter, r *http.Request) error {
	topic := r.URL.Query().Get("topic_id")
	if topic != "" && !validID(topic) {
		return fail(422, "主题 ID 无效")
	}
	return s.list(w, r, `SELECT row_to_json(x) FROM (SELECT ta.topic_id,t.name AS topic_name,ta.article_id,a.title_original,a.title_zh,a.canonical_url,ta.filter_reason,a.published_at FROM topic_article ta JOIN article a ON a.id=ta.article_id JOIN topic t ON t.id=ta.topic_id WHERE ta.visibility='filtered' AND ($1='' OR ta.topic_id::text=$1) ORDER BY ta.filter_reason,a.id) x`, topic)
}

func (s *Server) restoreFiltered(w http.ResponseWriter, r *http.Request, articleID string) error {
	if !validID(articleID) {
		return fail(422, "文章 ID 无效")
	}
	var in struct {
		Topic string `json:"topic_id"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	if in.Topic != "" && !validID(in.Topic) {
		return fail(422, "主题 ID 无效")
	}
	return s.mutate(w, r, in, 200, func(tx *sql.Tx) (any, error) {
		topicID := in.Topic
		if topicID == "" {
			rows, err := tx.QueryContext(r.Context(), `SELECT topic_id FROM topic_article WHERE article_id=$1 AND visibility='filtered' ORDER BY topic_id`, articleID)
			if err != nil {
				return nil, err
			}
			ids := []string{}
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					rows.Close()
					return nil, err
				}
				ids = append(ids, id)
			}
			rows.Close()
			if len(ids) == 0 {
				return nil, fail(404, "没有可恢复的过滤记录")
			}
			if len(ids) > 1 {
				return nil, fail(422, "同一文章在多个主题被过滤，请指定 topic_id")
			}
			topicID = ids[0]
		}
		res, err := tx.ExecContext(r.Context(), `UPDATE topic_article SET visibility='visible',filter_reason=NULL,first_ready_at=coalesce(first_ready_at,now()),rank_score=coalesce(rank_score,0) WHERE topic_id=$1 AND article_id=$2 AND visibility='filtered'`, topicID, articleID)
		if err != nil {
			return nil, err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return nil, fail(404, "过滤记录不存在")
		}
		return map[string]any{"article_id": articleID, "topic_id": topicID, "visibility": "visible"}, nil
	})
}
