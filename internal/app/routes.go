package app

import (
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/lib/pq"
	"info-radar/internal/collector"
	"net/http"
	"strings"
	"time"
)

func (s *Server) route(w http.ResponseWriter, r *http.Request) error {
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/")
	parts := strings.Split(path, "/")
	if len(parts) > 1 && parts[0] != "sources" && !validID(parts[1]) {
		return fail(422, "资源 ID 无效")
	}
	switch {
	case path == "topics" && r.Method == "GET":
		return s.list(w, r, `SELECT row_to_json(t) FROM (SELECT * FROM topic ORDER BY created_at,id) t`)
	case path == "topics" && r.Method == "POST":
		return s.createTopic(w, r)
	case len(parts) == 2 && parts[0] == "topics" && r.Method == "PATCH":
		return s.editTopic(w, r, parts[1])
	case path == "topic-drafts" && r.Method == "POST":
		return s.draft(w, r)
	case path == "sources/preview" && r.Method == "POST":
		return s.preview(w, r)
	case path == "sources" && r.Method == "GET":
		return s.list(w, r, `SELECT row_to_json(x) FROM (SELECT ts.id,ts.topic_id,ts.source_id,ts.enabled,ts.revision,s.canonical_url AS url,ts.last_success_at,ts.last_error,ts.initial_days,ts.initialized FROM topic_source ts JOIN source s ON s.id=ts.source_id ORDER BY ts.created_at DESC) x`)
	case len(parts) == 3 && parts[0] == "topics" && parts[2] == "subscriptions" && r.Method == "POST":
		return s.subscribe(w, r, parts[1])
	case len(parts) == 2 && parts[0] == "subscriptions" && r.Method == "PATCH":
		return s.toggleSubscription(w, r, parts[1])
	case path == "schedules" && r.Method == "GET":
		return s.list(w, r, `SELECT row_to_json(s) FROM schedule s ORDER BY next_run_at`)
	case len(parts) == 2 && parts[0] == "schedules" && r.Method == "PUT":
		return s.editSchedule(w, r, parts[1])
	case path == "runs" && r.Method == "POST":
		return s.startRun(w, r)
	case path == "runs" && r.Method == "GET":
		return s.list(w, r, `SELECT row_to_json(x) FROM (SELECT id,topic_id,kind,status,attempt,error,result,created_at,finished_at,available_at FROM run ORDER BY created_at DESC LIMIT 100) x`)
	case len(parts) == 2 && parts[0] == "runs" && r.Method == "GET":
		var data []byte
		err := s.DB.QueryRowContext(r.Context(), `SELECT jsonb_build_object('id',r.id,'run_id',r.id,'topic_id',r.topic_id,'kind',r.kind,'status',r.status,'attempt',r.attempt,'error',r.error,'result',r.result,'created_at',r.created_at,'steps',coalesce((SELECT jsonb_agg(to_jsonb(st)) FROM run_step st WHERE st.run_id=r.id),'[]'::jsonb)) FROM run r WHERE r.id=$1`, parts[1]).Scan(&data)
		if err != nil {
			return err
		}
		write(w, 200, json.RawMessage(data))
		return nil
	case len(parts) == 3 && parts[0] == "runs" && parts[2] == "retry" && r.Method == "POST":
		return s.retryRun(w, r, parts[1])
	case path == "feed" && r.Method == "GET":
		return s.feed(w, r)
	case len(parts) == 2 && parts[0] == "articles" && r.Method == "GET":
		return s.article(w, r, parts[1])
	case len(parts) == 3 && parts[0] == "articles" && parts[2] == "state" && r.Method == "PATCH":
		return s.readState(w, r, parts[1])
	case path == "usage" && r.Method == "GET":
		return s.usage(w, r)
	case path == "providers" && r.Method == "GET":
		write(w, 200, map[string]any{"items": []any{map[string]any{"id": "deepseek", "model": s.Config.Model, "configured": keyFileConfigured(s.Config.KeyFile), "data_sent": []string{"标题", "临时文本片段", "主题约束"}, "privacy": "正文仅在内存处理，发送至 DeepSeek；不保存原始请求或密钥。"}}})
		return nil
	case path == "filtered" && r.Method == "GET":
		return s.list(w, r, `SELECT row_to_json(x) FROM (SELECT ta.topic_id,ta.article_id,a.title_original,ta.filter_reason FROM topic_article ta JOIN article a ON a.id=ta.article_id WHERE ta.visibility='filtered') x`)
	default:
		return fail(404, "接口不存在")
	}
}

type topicInput struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Interests   []string `json:"interests"`
	Exclude     []string `json:"exclude"`
	Interval    int      `json:"interval_minutes"`
}

func (s *Server) createTopic(w http.ResponseWriter, r *http.Request) error {
	var in topicInput
	if err := decode(r, &in); err != nil {
		return err
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len([]rune(in.Name)) > 80 || len(in.Description) > 10000 {
		return fail(422, "主题名称或描述长度无效")
	}
	if in.Interval == 0 {
		in.Interval = 120
	}
	if in.Interval < 1 || in.Interval > 10080 {
		return fail(422, "周期范围为 1–10080 分钟")
	}
	if in.Interests == nil {
		in.Interests = []string{}
	}
	if in.Exclude == nil {
		in.Exclude = []string{}
	}
	return s.mutate(w, r, in, 201, func(tx *sql.Tx) (any, error) {
		config, _ := json.Marshal(map[string]any{"interests": in.Interests, "exclude": in.Exclude})
		var id string
		err := tx.QueryRowContext(r.Context(), `INSERT INTO topic(name,description,config) VALUES($1,$2,$3) RETURNING id`, in.Name, in.Description, string(config)).Scan(&id)
		if err != nil {
			var pe *pq.Error
			if errors.As(err, &pe) && pe.Code == "23505" {
				return nil, fail(409, "主题名称已存在")
			}
			return nil, err
		}
		if _, err := tx.ExecContext(r.Context(), `INSERT INTO schedule(topic_id,interval_minutes,next_run_at) VALUES($1,$2,now()+($2::integer * interval '1 minute'))`, id, in.Interval); err != nil {
			return nil, err
		}
		return queryJSON(tx, r, `SELECT row_to_json(t) FROM topic t WHERE id=$1`, id)
	})
}
func (s *Server) editTopic(w http.ResponseWriter, r *http.Request, id string) error {
	v, err := rev(r)
	if err != nil {
		return err
	}
	var in struct {
		Enabled bool `json:"enabled"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	result, err := s.DB.ExecContext(r.Context(), `UPDATE topic SET enabled=$1,revision=revision+1 WHERE id=$2 AND revision=$3`, in.Enabled, id, v)
	if err := checkRows(result, err); err != nil {
		return err
	}
	write(w, 200, map[string]any{"id": id, "revision": v + 1, "enabled": in.Enabled})
	return nil
}
func (s *Server) draft(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Description string `json:"description"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	if strings.TrimSpace(in.Description) == "" || len(in.Description) > 10000 {
		return fail(422, "请输入 1–10000 字节的兴趣描述")
	}
	return s.mutate(w, r, in, 202, func(tx *sql.Tx) (any, error) {
		b, _ := json.Marshal(in)
		var id string
		err := tx.QueryRowContext(r.Context(), `INSERT INTO run(kind,params) VALUES('topic_draft',$1) RETURNING id`, string(b)).Scan(&id)
		return map[string]string{"run_id": id, "status": "queued"}, err
	})
}
func (s *Server) preview(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		URL string `json:"url"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	address, err := collector.Canonical(in.URL)
	if err != nil {
		return fail(422, "请输入公开 RSS/Atom URL")
	}
	page, err := s.RSS.Fetch(r.Context(), address, "", "")
	if err != nil {
		return fail(422, "试采失败："+err.Error())
	}
	keys := []string{}
	for _, i := range page.Items {
		keys = append(keys, i.Key)
	}
	samples := page.Items
	if len(samples) > 5 {
		samples = samples[:5]
	}
	meta, _ := json.Marshal(map[string]any{"keys": keys, "samples": samples, "warnings": page.Warnings})
	var id string
	if err := s.DB.QueryRowContext(r.Context(), `INSERT INTO source_preview(url,metadata) VALUES($1,$2) RETURNING id`, address, string(meta)).Scan(&id); err != nil {
		return err
	}
	write(w, 200, map[string]any{"preview_id": id, "url": address, "items": samples, "count": len(page.Items), "warnings": page.Warnings})
	return nil
}
func (s *Server) subscribe(w http.ResponseWriter, r *http.Request, topic string) error {
	var in struct {
		Preview string `json:"preview_id"`
		Days    *int   `json:"initial_days"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	if !validID(in.Preview) {
		return fail(422, "请先试采并确认来源")
	}
	days := 7
	if in.Days != nil {
		days = *in.Days
	}
	if days < 0 || days > 365 {
		return fail(422, "回溯天数须为 0–365")
	}
	return s.mutate(w, r, in, 201, func(tx *sql.Tx) (any, error) {
		var url string
		var meta []byte
		if err := tx.QueryRowContext(r.Context(), `SELECT url,metadata FROM source_preview WHERE id=$1 AND expires_at>now()`, in.Preview).Scan(&url, &meta); err != nil {
			return nil, fail(422, "试采结果已过期，请重新试采")
		}
		var exists bool
		if err := tx.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM topic WHERE id=$1)`, topic).Scan(&exists); err != nil {
			return nil, err
		}
		if !exists {
			return nil, sql.ErrNoRows
		}
		var source string
		if err := tx.QueryRowContext(r.Context(), `INSERT INTO source(connector,canonical_url,scope_key) VALUES('rss',$1,'') ON CONFLICT(connector,canonical_url,scope_key) DO UPDATE SET canonical_url=excluded.canonical_url RETURNING id`, url).Scan(&source); err != nil {
			return nil, err
		}
		var obj struct {
			Keys []string `json:"keys"`
		}
		_ = json.Unmarshal(meta, &obj)
		baseline := "[]"
		if days == 0 {
			b, _ := json.Marshal(obj.Keys)
			baseline = string(b)
		}
		var id string
		err := tx.QueryRowContext(r.Context(), `INSERT INTO topic_source(topic_id,source_id,initial_days,baseline_keys) VALUES($1,$2,$3,$4) ON CONFLICT(topic_id,source_id) DO UPDATE SET enabled=true,revision=topic_source.revision+1 RETURNING id`, topic, source, days, baseline).Scan(&id)
		if err != nil {
			return nil, err
		}
		var runID string
		params, _ := json.Marshal(map[string]string{"subscription_id": id})
		err = tx.QueryRowContext(r.Context(), `INSERT INTO run(topic_id,kind,params) VALUES($1,'subscription',$2) RETURNING id`, topic, string(params)).Scan(&runID)
		return map[string]string{"id": id, "run_id": runID}, err
	})
}
func (s *Server) toggleSubscription(w http.ResponseWriter, r *http.Request, id string) error {
	v, err := rev(r)
	if err != nil {
		return err
	}
	var in struct {
		Enabled bool `json:"enabled"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	res, err := s.DB.ExecContext(r.Context(), `UPDATE topic_source SET enabled=$1,revision=revision+1 WHERE id=$2 AND revision=$3`, in.Enabled, id, v)
	if err := checkRows(res, err); err != nil {
		return err
	}
	write(w, 200, map[string]any{"id": id, "revision": v + 1})
	return nil
}
func (s *Server) editSchedule(w http.ResponseWriter, r *http.Request, id string) error {
	v, err := rev(r)
	if err != nil {
		return err
	}
	var in struct {
		Interval int    `json:"interval_minutes"`
		Enabled  bool   `json:"enabled"`
		Timezone string `json:"timezone"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	if in.Interval < 1 || in.Interval > 10080 {
		return fail(422, "周期范围为 1–10080 分钟")
	}
	if _, err := time.LoadLocation(in.Timezone); err != nil {
		return fail(422, "无效时区")
	}
	res, err := s.DB.ExecContext(r.Context(), `UPDATE schedule SET interval_minutes=$1,enabled=$2,timezone=$3,next_run_at=now()+($1::integer * interval '1 minute'),revision=revision+1 WHERE id=$4 AND revision=$5`, in.Interval, in.Enabled, in.Timezone, id, v)
	if err := checkRows(res, err); err != nil {
		return err
	}
	write(w, 200, map[string]any{"id": id, "revision": v + 1})
	return nil
}
func (s *Server) startRun(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Topic string `json:"topic_id"`
		Kind  string `json:"kind"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	if !validID(in.Topic) || in.Kind != "subscription" {
		return fail(422, "M1 支持 topic_id 与 kind=subscription")
	}
	return s.mutate(w, r, in, 202, func(tx *sql.Tx) (any, error) {
		var enabled bool
		if err := tx.QueryRowContext(r.Context(), `SELECT enabled FROM topic WHERE id=$1`, in.Topic).Scan(&enabled); err != nil {
			return nil, err
		}
		if !enabled {
			return nil, fail(409, "主题已暂停")
		}
		var id string
		err := tx.QueryRowContext(r.Context(), `INSERT INTO run(topic_id,kind) VALUES($1,'subscription') RETURNING id`, in.Topic).Scan(&id)
		return map[string]string{"run_id": id, "status": "queued"}, err
	})
}
func (s *Server) retryRun(w http.ResponseWriter, r *http.Request, id string) error {
	return s.mutate(w, r, map[string]string{"id": id}, 202, func(tx *sql.Tx) (any, error) {
		var newID string
		err := tx.QueryRowContext(r.Context(), `INSERT INTO run(topic_id,kind,params,parent_id) SELECT topic_id,kind,params,id FROM run WHERE id=$1 AND status IN ('failed','partial') RETURNING id`, id).Scan(&newID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fail(409, "仅失败或部分失败的任务可重试")
		}
		return map[string]string{"run_id": newID, "status": "queued"}, err
	})
}
