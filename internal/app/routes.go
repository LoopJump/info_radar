package app

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

func (s *Server) route(w http.ResponseWriter, r *http.Request) error {
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/")
	parts := strings.Split(path, "/")
	if len(parts) > 1 && parts[0] != "sources" && parts[0] != "preferences" && path != "schedules/preview" && !validID(parts[1]) {
		return fail(422, "资源 ID 无效")
	}
	switch {
	case path == "home" && r.Method == "GET":
		return s.home(w, r)
	case path == "editions" && r.Method == "GET":
		return s.listEditions(w, r)
	case len(parts) == 3 && parts[0] == "editions" && parts[2] == "versions" && r.Method == "GET":
		return s.listEditionVersions(w, r, parts[1])
	case len(parts) == 4 && parts[0] == "editions" && parts[2] == "versions" && r.Method == "GET":
		return s.getEditionVersion(w, r, parts[1], parts[3])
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
		return s.listSources(w, r)
	case len(parts) == 3 && parts[0] == "sources" && parts[2] == "rules" && r.Method == "GET":
		return s.listRules(w, r, parts[1])
	case len(parts) == 3 && parts[0] == "sources" && parts[2] == "rules" && r.Method == "POST":
		return s.applyRules(w, r, parts[1])
	case len(parts) == 4 && parts[0] == "sources" && parts[2] == "rules" && parts[3] == "preview" && r.Method == "POST":
		return s.previewRules(w, r, parts[1])
	case len(parts) == 4 && parts[0] == "sources" && parts[2] == "rules" && parts[3] == "repair" && r.Method == "POST":
		return s.repairRules(w, r, parts[1])
	case len(parts) == 4 && parts[0] == "sources" && parts[2] == "rules" && parts[3] == "rollback" && r.Method == "POST":
		return s.rollbackRules(w, r, parts[1])
	case path == "source-candidates" && r.Method == "GET":
		return s.listCandidates(w, r)
	case len(parts) == 2 && parts[0] == "source-candidates" && r.Method == "PATCH":
		return s.editCandidate(w, r, parts[1])
	case len(parts) == 3 && parts[0] == "source-candidates" && parts[2] == "subscribe" && r.Method == "POST":
		return s.subscribeCandidate(w, r, parts[1])
	case len(parts) == 3 && parts[0] == "topics" && parts[2] == "subscriptions" && r.Method == "POST":
		return s.subscribe(w, r, parts[1])
	case len(parts) == 2 && parts[0] == "subscriptions" && r.Method == "PATCH":
		return s.toggleSubscription(w, r, parts[1])
	case path == "schedules" && r.Method == "GET":
		return s.list(w, r, `SELECT row_to_json(s) FROM schedule s ORDER BY next_run_at`)
	case len(parts) == 2 && parts[0] == "schedules" && r.Method == "PUT":
		return s.editSchedule(w, r, parts[1])
	case path == "schedules/preview" && r.Method == "POST":
		return s.previewSchedule(w, r)
	case path == "runs" && r.Method == "POST":
		return s.startRun(w, r)
	case path == "runs" && r.Method == "GET":
		return s.list(w, r, `SELECT row_to_json(x) FROM (SELECT id,topic_id,kind,status,attempt,error,result,created_at,finished_at,available_at FROM run ORDER BY created_at DESC LIMIT 100) x`)
	case len(parts) == 2 && parts[0] == "runs" && r.Method == "GET":
		var data []byte
		err := s.DB.QueryRowContext(r.Context(), `SELECT jsonb_build_object('id',r.id,'run_id',r.id,'topic_id',r.topic_id,'kind',r.kind,'status',r.status,'attempt',r.attempt,'error',r.error,'result',r.result,'created_at',r.created_at,'steps',coalesce((SELECT jsonb_agg(to_jsonb(st)) FROM run_step st WHERE st.run_id=r.id),'[]'::jsonb),'search_queries',coalesce((SELECT jsonb_agg(to_jsonb(sq) ORDER BY sq.round,sq.created_at) FROM search_query sq WHERE sq.run_id=r.id),'[]'::jsonb)) FROM run r WHERE r.id=$1`, parts[1]).Scan(&data)
		if err != nil {
			return err
		}
		write(w, 200, json.RawMessage(data))
		return nil
	case len(parts) == 3 && parts[0] == "runs" && parts[2] == "retry" && r.Method == "POST":
		return s.retryRun(w, r, parts[1])
	case path == "feed" && r.Method == "GET":
		return s.feed(w, r)
	case path == "search" && r.Method == "GET":
		return s.search(w, r)
	case len(parts) == 2 && parts[0] == "articles" && r.Method == "GET":
		return s.article(w, r, parts[1])
	case len(parts) == 3 && parts[0] == "articles" && parts[2] == "state" && r.Method == "PATCH":
		return s.readState(w, r, parts[1])
	case len(parts) == 3 && parts[0] == "articles" && parts[2] == "analysis" && r.Method == "POST":
		return s.requestDeepAnalysis(w, r, parts[1])
	case path == "feedback" && r.Method == "POST":
		return s.createFeedback(w, r)
	case len(parts) == 3 && parts[0] == "feedback" && parts[2] == "revoke" && r.Method == "POST":
		return s.revokeFeedback(w, r, parts[1])
	case path == "preferences" && r.Method == "GET":
		return s.getPreferences(w, r)
	case path == "preferences" && r.Method == "PATCH":
		return s.patchPreferences(w, r)
	case path == "preferences/rebuild" && r.Method == "POST":
		return s.rebuildPreferences(w, r)
	case path == "preferences/reset" && r.Method == "POST":
		return s.resetPreferences(w, r)
	case path == "preferences/rollback" && r.Method == "POST":
		return s.rollbackPreferences(w, r)
	case path == "usage" && r.Method == "GET":
		return s.usage(w, r)
	case path == "providers" && r.Method == "GET":
		searchProviders := []any{}
		for _, name := range s.Search.Names() {
			p, _ := s.Search.Get(name)
			searchProviders = append(searchProviders, map[string]any{"id": name, "configured": p != nil && p.Configured()})
		}
		write(w, 200, map[string]any{"items": []any{map[string]any{"id": "deepseek", "model": s.Config.Model, "configured": keyFileConfigured(s.Config.KeyFile), "data_sent": []string{"标题", "临时文本片段", "主题约束"}, "privacy": "正文仅在内存处理，发送至 DeepSeek；不保存原始请求或密钥。"}}, "search_providers": searchProviders})
		return nil
	case path == "filtered" && r.Method == "GET":
		return s.listFiltered(w, r)
	case len(parts) == 3 && parts[0] == "filtered" && parts[2] == "restore" && r.Method == "POST":
		return s.restoreFiltered(w, r, parts[1])
	default:
		return fail(404, "接口不存在")
	}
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
	var kind string
	if err := s.DB.QueryRowContext(r.Context(), `SELECT kind FROM schedule WHERE id=$1`, id).Scan(&kind); err != nil {
		return err
	}
	next := time.Now().Add(time.Duration(in.Interval) * time.Minute)
	if (kind == "top10" || kind == "brief") && in.Interval%1440 == 0 {
		loc, _ := time.LoadLocation(in.Timezone)
		local := time.Now().In(loc)
		days := in.Interval / 1440
		next = time.Date(local.Year(), local.Month(), local.Day()+days, 0, 0, 0, 0, loc)
	}
	res, err := s.DB.ExecContext(r.Context(), `UPDATE schedule SET interval_minutes=$1,enabled=$2,timezone=$3,next_run_at=$4,revision=revision+1 WHERE id=$5 AND revision=$6`, in.Interval, in.Enabled, in.Timezone, next, id, v)
	if err := checkRows(res, err); err != nil {
		return err
	}
	write(w, 200, map[string]any{"id": id, "revision": v + 1})
	return nil
}
func (s *Server) startRun(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Topic    string `json:"topic_id"`
		Kind     string `json:"kind"`
		SourceID string `json:"source_id"`
		Range    *struct {
			Start time.Time `json:"start"`
			End   time.Time `json:"end"`
		} `json:"range"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	switch in.Kind {
	case "subscription", "search", "discovery":
		if !validID(in.Topic) {
			return fail(422, "主题 ID 无效")
		}
	case "backfill":
		if !validID(in.Topic) {
			return fail(422, "主题 ID 无效")
		}
		if in.Range == nil || in.Range.Start.IsZero() || in.Range.End.IsZero() || !in.Range.End.After(in.Range.Start) {
			return fail(422, "回溯需要有效的起止时间")
		}
		if in.Range.End.Sub(in.Range.Start) > 366*24*time.Hour {
			return fail(422, "回溯区间不能超过 366 天")
		}
	case "top10", "brief":
		if in.Topic != "" && !validID(in.Topic) {
			return fail(422, "主题 ID 无效")
		}
		if in.Range != nil && (in.Range.Start.IsZero() || in.Range.End.IsZero() || !in.Range.End.After(in.Range.Start)) {
			return fail(422, "交付窗口无效")
		}
		if in.Range != nil && in.Range.End.Sub(in.Range.Start) > 366*24*time.Hour {
			return fail(422, "交付窗口不能超过 366 天")
		}
	default:
		return fail(422, "支持 subscription、search、discovery、backfill、top10、brief")
	}
	if in.SourceID != "" && !validID(in.SourceID) {
		return fail(422, "来源 ID 无效")
	}
	return s.mutate(w, r, in, 202, func(tx *sql.Tx) (any, error) {
		if in.Topic != "" {
			var enabled bool
			if err := tx.QueryRowContext(r.Context(), `SELECT enabled FROM topic WHERE id=$1`, in.Topic).Scan(&enabled); err != nil {
				return nil, err
			}
			if !enabled {
				return nil, fail(409, "主题已暂停")
			}
		}
		params := map[string]any{}
		if in.Range != nil && (in.Kind == "backfill" || in.Kind == "top10" || in.Kind == "brief") {
			params["range"] = map[string]any{"start": in.Range.Start, "end": in.Range.End}
		}
		if in.Kind == "backfill" && in.SourceID != "" {
			var exists bool
			if err := tx.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM topic_source WHERE topic_id=$1 AND source_id=$2)`, in.Topic, in.SourceID).Scan(&exists); err != nil {
				return nil, err
			}
			if !exists {
				return nil, fail(422, "来源不属于该主题")
			}
			params["source_id"] = in.SourceID
		}
		raw, _ := json.Marshal(params)
		var topicArg any
		if in.Topic != "" {
			topicArg = in.Topic
		}
		var id string
		err := tx.QueryRowContext(r.Context(), `INSERT INTO run(topic_id,kind,params) VALUES($1,$2,$3) RETURNING id`, topicArg, in.Kind, string(raw)).Scan(&id)
		return map[string]string{"run_id": id, "status": "queued"}, err
	})
}

func (s *Server) previewSchedule(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Interval int       `json:"interval_minutes"`
		Timezone string    `json:"timezone"`
		Count    int       `json:"count"`
		From     time.Time `json:"from"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	if in.Interval < 1 || in.Interval > 10080 {
		return fail(422, "周期范围为 1–10080 分钟")
	}
	if in.Timezone == "" {
		in.Timezone = "Asia/Shanghai"
	}
	loc, err := time.LoadLocation(in.Timezone)
	if err != nil {
		return fail(422, "无效时区")
	}
	if in.Count == 0 {
		in.Count = 5
	}
	if in.Count < 1 || in.Count > 20 {
		return fail(422, "预览次数范围为 1–20")
	}
	start := in.From
	if start.IsZero() {
		start = time.Now()
	}
	start = start.In(loc)
	items := make([]string, 0, in.Count)
	for i := 1; i <= in.Count; i++ {
		next := start.Add(time.Duration(i*in.Interval) * time.Minute)
		items = append(items, next.Format(time.RFC3339))
	}
	write(w, 200, map[string]any{"items": items, "timezone": in.Timezone, "interval_minutes": in.Interval})
	return nil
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
