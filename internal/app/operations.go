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

func (s *Server) listRuns(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	kind, topic, from, to := q.Get("kind"), q.Get("topic_id"), q.Get("from"), q.Get("to")
	if topic != "" && !validID(topic) {
		return fail(422, "主题 ID 无效")
	}
	switch kind {
	case "", "topic_draft", "subscription", "search", "discovery", "backfill", "deep_analysis", "top10", "brief":
	default:
		return fail(422, "任务类型无效")
	}
	for _, raw := range []string{from, to} {
		if raw != "" {
			if _, err := time.Parse(time.RFC3339, raw); err != nil {
				return fail(422, "时间必须为带时区时间")
			}
		}
	}
	limit, err := intQuery(r, "limit", 100, 200)
	if err != nil {
		return err
	}
	items, err := store.List(r.Context(), s.DB, `SELECT row_to_json(x) FROM (SELECT id,topic_id,kind,trigger,status,attempt,error,result,schedule_id,parent_id,scheduled_at,created_at,finished_at,available_at,
		CASE WHEN finished_at IS NULL THEN NULL ELSE round(extract(epoch FROM (finished_at-created_at))*1000)::bigint END AS duration_ms
		FROM run WHERE ($1='' OR kind=$1) AND ($2='' OR topic_id::text=$2)
		AND (NULLIF($3,'') IS NULL OR created_at>=NULLIF($3,'')::timestamptz)
		AND (NULLIF($4,'') IS NULL OR created_at<NULLIF($4,'')::timestamptz)
		ORDER BY created_at DESC,id DESC LIMIT $5) x`, kind, topic, from, to, limit)
	if err != nil {
		return err
	}
	write(w, 200, map[string]any{"items": items, "next_cursor": nil, "as_of": time.Now().UTC()})
	return nil
}

func (s *Server) runDetail(w http.ResponseWriter, r *http.Request, id string) error {
	var data []byte
	err := s.DB.QueryRowContext(r.Context(), `SELECT jsonb_build_object(
 'id',r.id,'run_id',r.id,'topic_id',r.topic_id,'kind',r.kind,'trigger',r.trigger,'status',r.status,'attempt',r.attempt,
 'error',r.error,'result',r.result,'params',r.params,'schedule_id',r.schedule_id,'parent_id',r.parent_id,
 'scheduled_at',r.scheduled_at,'available_at',r.available_at,'created_at',r.created_at,'finished_at',r.finished_at,
 'duration_ms',CASE WHEN r.finished_at IS NULL THEN NULL ELSE round(extract(epoch FROM (r.finished_at-r.created_at))*1000)::bigint END,
 'steps',coalesce((SELECT jsonb_agg(jsonb_build_object(
   'id',st.id,'run_id',st.run_id,'source_id',st.source_id,'status',st.status,'count',st.count,'error_code',st.error_code,
   'duration_ms',st.duration_ms,'created_at',st.created_at,'diagnostics_available',st.diagnostics<>'{}'::jsonb,
   'source_url',(SELECT s.canonical_url FROM source s WHERE s.id=st.source_id),
   'connector',(SELECT s.connector FROM source s WHERE s.id=st.source_id)
 ) ORDER BY st.created_at) FROM run_step st WHERE st.run_id=r.id),'[]'::jsonb),
 'search_queries',coalesce((SELECT jsonb_agg(to_jsonb(sq) ORDER BY sq.round,sq.created_at) FROM search_query sq WHERE sq.run_id=r.id),'[]'::jsonb),
 'usage',coalesce((SELECT jsonb_build_object(
   'calls',count(*),'succeeded_calls',count(*) FILTER(WHERE status='succeeded'),
   'failed_calls',count(*) FILTER(WHERE status IN ('failed','invalid_output','unknown')),
   'input_tokens',sum((tokens->>'prompt_tokens')::bigint),'output_tokens',sum((tokens->>'completion_tokens')::bigint),
   'avg_latency_ms',round(avg(latency_ms))::int,'estimated_cost',sum(cost),
   'currencies',coalesce(jsonb_agg(DISTINCT currency) FILTER(WHERE currency IS NOT NULL),'[]'::jsonb)
 ) FROM usage_call WHERE run_id=r.id),'{}'::jsonb)
) FROM run r WHERE r.id=$1`, id).Scan(&data)
	if err != nil {
		return err
	}
	write(w, 200, json.RawMessage(data))
	return nil
}

func (s *Server) stepDiagnostics(w http.ResponseWriter, r *http.Request, id string) error {
	if !validID(id) {
		return fail(422, "步骤 ID 无效")
	}
	if !developerActive(r) {
		return fail(403, "请先验证口令开启开发者模式（15 分钟有效）")
	}
	var data []byte
	err := s.DB.QueryRowContext(r.Context(), `SELECT jsonb_build_object(
 'step',jsonb_build_object('id',st.id,'run_id',st.run_id,'source_id',st.source_id,'status',st.status,'count',st.count,'error_code',st.error_code,'duration_ms',st.duration_ms,'created_at',st.created_at,'diagnostics',st.diagnostics),
 'run',jsonb_build_object('id',r.id,'kind',r.kind,'trigger',r.trigger,'status',r.status,'attempt',r.attempt,'error',r.error,'params',r.params,'created_at',r.created_at,'finished_at',r.finished_at,'scheduled_at',r.scheduled_at),
 'source',(SELECT jsonb_build_object('id',s.id,'connector',s.connector,'url',regexp_replace(s.canonical_url,'[?#].*$','')) FROM source s WHERE s.id=st.source_id),
 'usage_calls',coalesce((SELECT jsonb_agg(jsonb_build_object(
   'attempt_id',u.attempt_id,'task',u.task,'provider',u.provider,'model',u.model,'template_version',u.template_version,
   'status',u.status,'tokens',u.tokens,'latency_ms',u.latency_ms,'cost',u.cost,'currency',u.currency,'called_at',u.called_at
 ) ORDER BY u.called_at) FROM usage_call u WHERE u.run_id=r.id),'[]'::jsonb),
 'search_queries',coalesce((SELECT jsonb_agg(jsonb_build_object(
   'round',sq.round,'provider',sq.provider,'query',sq.query,'hit_count',sq.hit_count,'new_count',sq.new_count,
   'duration_ms',sq.duration_ms,'status',sq.status,'error',sq.error
 ) ORDER BY sq.round,sq.created_at) FROM search_query sq WHERE sq.run_id=r.id),'[]'::jsonb),
 'developer_mode',true,'generated_at',now()
) FROM run_step st JOIN run r ON r.id=st.run_id WHERE st.id=$1`, id).Scan(&data)
	if err != nil {
		return err
	}
	write(w, 200, json.RawMessage(data))
	return nil
}

func (s *Server) replayStep(w http.ResponseWriter, r *http.Request, id string) error {
	if !validID(id) {
		return fail(422, "步骤 ID 无效")
	}
	var in struct {
		Confirm bool `json:"confirm"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	if !in.Confirm {
		return fail(422, "单步重跑会重新抓取来源并可能产生模型调用费用，请传 confirm=true 确认")
	}
	return s.mutate(w, r, map[string]any{"id": id, "confirm": true}, 202, func(tx *sql.Tx) (any, error) {
		var runID, kind, topicID string
		var paramsRaw []byte
		var sourceID sql.NullString
		err := tx.QueryRowContext(r.Context(), `SELECT r.id::text,r.kind,coalesce(r.topic_id::text,''),r.params,st.source_id::text FROM run_step st JOIN run r ON r.id=st.run_id WHERE st.id=$1`, id).Scan(&runID, &kind, &topicID, &paramsRaw, &sourceID)
		if err != nil {
			return nil, err
		}
		if !sourceID.Valid || sourceID.String == "" {
			return nil, fail(422, "该步骤不支持单步重跑")
		}
		if kind != "subscription" && kind != "backfill" {
			return nil, fail(422, "仅采集步骤支持单步重跑")
		}
		params := map[string]any{}
		_ = json.Unmarshal(paramsRaw, &params)
		params["source_id"] = sourceID.String
		if kind == "subscription" {
			var subID string
			if err := tx.QueryRowContext(r.Context(), `SELECT id::text FROM topic_source WHERE topic_id=$1 AND source_id=$2`, topicID, sourceID.String).Scan(&subID); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return nil, fail(409, "订阅关系不存在，无法重跑该步骤")
				}
				return nil, err
			}
			params["subscription_id"] = subID
		}
		raw, _ := json.Marshal(params)
		var newID string
		err = tx.QueryRowContext(r.Context(), `INSERT INTO run(topic_id,kind,params,parent_id,trigger) VALUES($1,$2,$3,$4,'replay') RETURNING id`, topicID, kind, string(raw), runID).Scan(&newID)
		if err != nil {
			return nil, err
		}
		return map[string]any{"run_id": newID, "status": "queued", "parent_id": runID, "source_id": sourceID.String, "warning": "单步重跑将重新抓取该来源并可能产生模型调用费用"}, nil
	})
}

func sanitizeURLString(raw string) string {
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		raw = raw[:i]
	}
	return raw
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) error {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return fail(500, "当前连接不支持事件流")
	}
	var lastID int64
	if v := r.Header.Get("Last-Event-ID"); v != "" {
		if parsed, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && parsed > 0 {
			lastID = parsed
		}
	}
	if lastID == 0 {
		_ = s.DB.QueryRowContext(r.Context(), `SELECT coalesce(max(id),0) FROM event_log`).Scan(&lastID)
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(200)
	flusher.Flush()
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	poll := time.NewTicker(time.Second)
	defer poll.Stop()
	for {
		select {
		case <-r.Context().Done():
			return nil
		case <-heartbeat.C:
			_, _ = w.Write([]byte(": ping\n\n"))
			flusher.Flush()
		case <-poll.C:
			rows, err := s.DB.QueryContext(r.Context(), `SELECT id,type,payload,created_at FROM event_log WHERE id>$1 ORDER BY id LIMIT 100`, lastID)
			if err != nil {
				return nil
			}
			for rows.Next() {
				var id int64
				var kind string
				var payload []byte
				var created time.Time
				if err := rows.Scan(&id, &kind, &payload, &created); err != nil {
					continue
				}
				lastID = id
				_, _ = w.Write([]byte("id: " + strconv.FormatInt(id, 10) + "\nevent: " + kind + "\ndata: " + string(payload) + "\n\n"))
			}
			rows.Close()
			flusher.Flush()
		}
	}
}
