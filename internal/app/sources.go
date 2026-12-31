package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"info-radar/internal/collector"
	"net/http"
	"strings"
)

var supportedConnectors = map[string]bool{"rss": true, "arxiv": true, "web": true, "github": true, "hackernews": true, "academic": true}

type previewMeta struct {
	Connector string           `json:"connector"`
	URL       string           `json:"url"`
	Rules     json.RawMessage  `json:"rules,omitempty"`
	Keys      []string         `json:"keys"`
	Samples   []collector.Item `json:"samples"`
	Warnings  []string         `json:"warnings"`
}

func (s *Server) preview(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		URL       string          `json:"url"`
		Connector string          `json:"connector"`
		Rules     json.RawMessage `json:"rules"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	connector := strings.ToLower(strings.TrimSpace(in.Connector))
	if connector == "" {
		connector = "rss"
	}
	if !supportedConnectors[connector] {
		return fail(422, "不支持的来源类型")
	}
	address, err := collector.Canonical(in.URL)
	if err != nil {
		return fail(422, "请输入公开来源 URL")
	}
	if connector == "web" {
		if len(in.Rules) > 0 && string(in.Rules) != "null" && string(in.Rules) != "{}" {
			if _, err := collector.ValidateWebRules(in.Rules); err != nil {
				return fail(422, "声明式规则无效")
			}
		} else {
			in.Rules = nil
		}
	} else {
		in.Rules = nil
	}
	page, err := s.collectorEngine().Fetch(r.Context(), collector.Request{Connector: connector, URL: address, Rules: in.Rules, Limit: 30})
	if err != nil {
		return fail(422, "试采失败："+err.Error())
	}
	rules := in.Rules
	if connector == "web" && len(page.Rules) > 0 {
		rules = page.Rules
	}
	keys := make([]string, len(page.Items))
	for i, item := range page.Items {
		keys[i] = item.Key
	}
	samples := page.Items
	if len(samples) > 5 {
		samples = samples[:5]
	}
	meta := previewMeta{Connector: connector, URL: address, Rules: rules, Keys: keys, Samples: samples, Warnings: page.Warnings}
	metaRaw, _ := json.Marshal(meta)
	var id string
	if err := s.DB.QueryRowContext(r.Context(), `INSERT INTO source_preview(url,metadata) VALUES($1,$2) RETURNING id`, address, string(metaRaw)).Scan(&id); err != nil {
		return err
	}
	out := map[string]any{"preview_id": id, "connector": connector, "url": address, "items": samples, "count": len(page.Items), "warnings": page.Warnings, "coverage_start": page.CoverageStart, "coverage_end": page.CoverageEnd}
	if len(rules) > 0 {
		out["rules"] = json.RawMessage(rules)
	}
	write(w, 200, out)
	return nil
}

func normalizeJSON(raw json.RawMessage) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return string(raw)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func ensureSourceRule(ctx interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, r *http.Request, sourceID string, rules json.RawMessage) error {
	if len(rules) == 0 || string(rules) == "null" {
		return nil
	}
	if _, err := collector.ValidateWebRules(rules); err != nil {
		return fail(422, "声明式规则无效")
	}
	var activeVersion int
	var activeRules []byte
	err := ctx.QueryRowContext(r.Context(), `SELECT version,rules FROM source_rule WHERE source_id=$1 AND active`, sourceID).Scan(&activeVersion, &activeRules)
	if err == nil && normalizeJSON(activeRules) == normalizeJSON(rules) {
		return nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var maxVersion int
	if err := ctx.QueryRowContext(r.Context(), `SELECT coalesce(max(version),0) FROM source_rule WHERE source_id=$1`, sourceID).Scan(&maxVersion); err != nil {
		return err
	}
	if activeVersion > 0 {
		if _, err := ctx.ExecContext(r.Context(), `UPDATE source_rule SET active=false WHERE source_id=$1 AND active`, sourceID); err != nil {
			return err
		}
	}
	validation, _ := json.Marshal(map[string]any{"source": "preview_confirmed"})
	_, err = ctx.ExecContext(r.Context(), `INSERT INTO source_rule(source_id,version,rules,validation,active) VALUES($1,$2,$3,$4,true)`, sourceID, maxVersion+1, string(rules), string(validation))
	return err
}

func (s *Server) createSubscriptionTx(r *http.Request, tx *sql.Tx, topicID, connector, address string, rules json.RawMessage, days int, baselineKeys []string) (map[string]any, error) {
	var source string
	if err := tx.QueryRowContext(r.Context(), `INSERT INTO source(connector,canonical_url,scope_key) VALUES($1,$2,'') ON CONFLICT(connector,canonical_url,scope_key) DO UPDATE SET canonical_url=excluded.canonical_url RETURNING id`, connector, address).Scan(&source); err != nil {
		return nil, err
	}
	if connector == "web" {
		if len(rules) == 0 || string(rules) == "null" {
			return nil, fail(422, "静态网页来源需要确认声明式规则")
		}
		if err := ensureSourceRule(tx, r, source, rules); err != nil {
			return nil, err
		}
	}
	baseline := "[]"
	if days == 0 {
		if baselineKeys == nil {
			baselineKeys = []string{}
		}
		b, _ := json.Marshal(baselineKeys)
		baseline = string(b)
	}
	var id string
	err := tx.QueryRowContext(r.Context(), `INSERT INTO topic_source(topic_id,source_id,initial_days,baseline_keys) VALUES($1,$2,$3,$4) ON CONFLICT(topic_id,source_id) DO UPDATE SET enabled=true,revision=topic_source.revision+1 RETURNING id`, topicID, source, days, baseline).Scan(&id)
	if err != nil {
		return nil, err
	}
	var runID string
	params, _ := json.Marshal(map[string]string{"subscription_id": id})
	err = tx.QueryRowContext(r.Context(), `INSERT INTO run(topic_id,kind,params) VALUES($1,'subscription',$2) RETURNING id`, topicID, string(params)).Scan(&runID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": id, "run_id": runID, "source_id": source, "connector": connector, "url": address}, nil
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
		var metaRaw []byte
		if err := tx.QueryRowContext(r.Context(), `SELECT url,metadata FROM source_preview WHERE id=$1 AND expires_at>now()`, in.Preview).Scan(&url, &metaRaw); err != nil {
			return nil, fail(422, "试采结果已过期，请重新试采")
		}
		var meta previewMeta
		if json.Unmarshal(metaRaw, &meta) != nil {
			return nil, fail(422, "试采结果无效，请重新试采")
		}
		if meta.Connector == "" {
			meta.Connector = "rss"
		}
		if meta.URL != "" {
			url = meta.URL
		}
		var exists bool
		if err := tx.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM topic WHERE id=$1)`, topic).Scan(&exists); err != nil {
			return nil, err
		}
		if !exists {
			return nil, sql.ErrNoRows
		}
		return s.createSubscriptionTx(r, tx, topic, meta.Connector, url, meta.Rules, days, meta.Keys)
	})
}

func (s *Server) listSources(w http.ResponseWriter, r *http.Request) error {
	return s.list(w, r, `SELECT row_to_json(x) FROM (SELECT ts.id,ts.topic_id,ts.source_id,ts.enabled,ts.revision,s.canonical_url AS url,s.connector,ts.last_success_at,ts.last_error,ts.initial_days,ts.initialized,coalesce((SELECT r.version FROM source_rule r WHERE r.source_id=s.id AND r.active ORDER BY r.version DESC LIMIT 1),0) AS rule_version,(SELECT round(avg(CASE WHEN st.status='succeeded' THEN 1 ELSE 0 END)::numeric,3) FROM (SELECT status FROM run_step WHERE source_id=s.id ORDER BY created_at DESC LIMIT 20) st) AS recent_success_rate FROM topic_source ts JOIN source s ON s.id=ts.source_id ORDER BY ts.created_at DESC) x`)
}

func (s *Server) loadWebSource(r *http.Request, id string) (string, json.RawMessage, int, error) {
	var connector, url string
	err := s.DB.QueryRowContext(r.Context(), `SELECT connector,canonical_url FROM source WHERE id=$1`, id).Scan(&connector, &url)
	if err != nil {
		return "", nil, 0, err
	}
	if connector != "web" {
		return "", nil, 0, fail(422, "仅静态网页来源支持声明式规则")
	}
	var version int
	var rules []byte
	err = s.DB.QueryRowContext(r.Context(), `SELECT version,rules FROM source_rule WHERE source_id=$1 AND active ORDER BY version DESC LIMIT 1`, id).Scan(&version, &rules)
	if errors.Is(err, sql.ErrNoRows) {
		return url, nil, 0, nil
	}
	if err != nil {
		return "", nil, 0, err
	}
	return url, rules, version, nil
}

func (s *Server) listRules(w http.ResponseWriter, r *http.Request, id string) error {
	if !validID(id) {
		return fail(422, "来源 ID 无效")
	}
	if _, _, _, err := s.loadWebSource(r, id); err != nil {
		return err
	}
	return s.list(w, r, `SELECT row_to_json(x) FROM (SELECT id,version,rules,validation,active,created_at FROM source_rule WHERE source_id=$1 ORDER BY version DESC) x`, id)
}

func (s *Server) previewRules(w http.ResponseWriter, r *http.Request, id string) error {
	if !validID(id) {
		return fail(422, "来源 ID 无效")
	}
	url, _, _, err := s.loadWebSource(r, id)
	if err != nil {
		return err
	}
	var in struct {
		Rules json.RawMessage `json:"rules"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	if _, err := collector.ValidateWebRules(in.Rules); err != nil {
		return fail(422, "声明式规则无效")
	}
	page, err := s.collectorEngine().Fetch(r.Context(), collector.Request{Connector: "web", URL: url, Rules: in.Rules, Limit: 30})
	if err != nil {
		return fail(422, "规则预览失败："+err.Error())
	}
	samples := page.Items
	if len(samples) > 5 {
		samples = samples[:5]
	}
	validation := ruleStats(page.Items, nil)
	write(w, 200, map[string]any{"url": url, "rules": json.RawMessage(in.Rules), "items": samples, "count": len(page.Items), "warnings": page.Warnings, "validation": validation})
	return nil
}

func ruleStats(newItems, oldItems []collector.Item) map[string]any {
	validation := map[string]any{"samples": len(newItems)}
	if len(newItems) == 0 {
		validation["title_complete_rate"] = 0.0
		validation["link_unique_rate"] = 0.0
		return validation
	}
	titleOK := 0
	unique := map[string]bool{}
	for _, item := range newItems {
		if strings.TrimSpace(item.Title) != "" {
			titleOK++
		}
		if item.URL != "" {
			unique[item.URL] = true
		}
	}
	validation["title_complete_rate"] = float64(titleOK) / float64(len(newItems))
	validation["link_unique_rate"] = float64(len(unique)) / float64(len(newItems))
	if len(oldItems) > 0 {
		oldSet := map[string]bool{}
		for _, item := range oldItems {
			oldSet[item.URL] = true
		}
		kept := 0
		for _, item := range newItems {
			if oldSet[item.URL] {
				kept++
			}
		}
		validation["old_sample_retention"] = float64(kept) / float64(len(oldItems))
	}
	return validation
}

func (s *Server) applyRules(w http.ResponseWriter, r *http.Request, id string) error {
	if !validID(id) {
		return fail(422, "来源 ID 无效")
	}
	url, oldRules, _, err := s.loadWebSource(r, id)
	if err != nil {
		return err
	}
	var in struct {
		Rules json.RawMessage `json:"rules"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	if _, err := collector.ValidateWebRules(in.Rules); err != nil {
		return fail(422, "声明式规则无效")
	}
	page, err := s.collectorEngine().Fetch(r.Context(), collector.Request{Connector: "web", URL: url, Rules: in.Rules, Limit: 30})
	if err != nil {
		return fail(422, "规则验证失败："+err.Error())
	}
	if len(page.Items) == 0 {
		return fail(422, "规则未匹配到任何条目")
	}
	validation := ruleStats(page.Items, nil)
	if validation["title_complete_rate"].(float64) < 0.95 || validation["link_unique_rate"].(float64) < 0.90 {
		return fail(422, "规则匹配质量不足")
	}
	if len(oldRules) > 0 {
		if oldPage, e := s.collectorEngine().Fetch(r.Context(), collector.Request{Connector: "web", URL: url, Rules: oldRules, Limit: 30}); e == nil {
			oldValidation := ruleStats(page.Items, oldPage.Items)
			if v, ok := oldValidation["old_sample_retention"].(float64); ok {
				validation["old_sample_retention"] = v
				if v < 0.80 {
					return fail(422, "新规则保留的旧样本不足")
				}
			}
		}
	}
	valRaw, _ := json.Marshal(validation)
	return s.mutate(w, r, in, 200, func(tx *sql.Tx) (any, error) {
		var active int
		var current []byte
		if err := tx.QueryRowContext(r.Context(), `SELECT version,rules FROM source_rule WHERE source_id=$1 AND active`, id).Scan(&active, &current); err == nil && normalizeJSON(current) == normalizeJSON(in.Rules) {
			return map[string]any{"source_id": id, "version": active, "rules": json.RawMessage(in.Rules), "validation": validation}, nil
		}
		var maxVersion int
		if err := tx.QueryRowContext(r.Context(), `SELECT coalesce(max(version),0) FROM source_rule WHERE source_id=$1`, id).Scan(&maxVersion); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(r.Context(), `UPDATE source_rule SET active=false WHERE source_id=$1 AND active`, id); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(r.Context(), `INSERT INTO source_rule(source_id,version,rules,validation,active) VALUES($1,$2,$3,$4,true)`, id, maxVersion+1, string(in.Rules), string(valRaw)); err != nil {
			return nil, err
		}
		diff := map[string]any{"before": map[string]any{"rules": json.RawMessage(current)}, "after": map[string]any{"rules": in.Rules}}
		if err := logChangeTx(r.Context(), tx, "source_rule/"+id, "admin", active, maxVersion+1, diff, json.RawMessage(valRaw), nil); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(r.Context(), `UPDATE config_state SET version=version+1,updated_at=now()`); err != nil {
			return nil, err
		}
		return map[string]any{"source_id": id, "version": maxVersion + 1, "rules": json.RawMessage(in.Rules), "validation": validation}, nil
	})
}

func (s *Server) repairRules(w http.ResponseWriter, r *http.Request, id string) error {
	if !validID(id) {
		return fail(422, "来源 ID 无效")
	}
	url, activeRules, activeVersion, err := s.loadWebSource(r, id)
	if err != nil {
		return err
	}
	var in struct {
		Rules json.RawMessage `json:"rules"`
	}
	_ = decode(r, &in)
	rules := activeRules
	if len(in.Rules) > 0 {
		rules = in.Rules
	}
	if len(rules) == 0 {
		return fail(422, "缺少旧规则，无法自动修复")
	}
	oldRules, err := collector.ValidateWebRules(rules)
	if err != nil {
		return fail(422, "旧规则无效")
	}
	newRules, validation, err := s.collectorEngine().RepairWeb(r.Context(), url, oldRules)
	if err != nil {
		return fail(422, "自动修复未通过验证："+err.Error())
	}
	raw, _ := json.Marshal(newRules)
	valRaw, _ := json.Marshal(validation)
	return s.mutate(w, r, map[string]string{"id": id}, 200, func(tx *sql.Tx) (any, error) {
		var maxVersion int
		if err := tx.QueryRowContext(r.Context(), `SELECT coalesce(max(version),0) FROM source_rule WHERE source_id=$1`, id).Scan(&maxVersion); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(r.Context(), `UPDATE source_rule SET active=false WHERE source_id=$1 AND active`, id); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(r.Context(), `INSERT INTO source_rule(source_id,version,rules,validation,active) VALUES($1,$2,$3,$4,true)`, id, maxVersion+1, string(raw), string(valRaw)); err != nil {
			return nil, err
		}
		diff := map[string]any{"before": map[string]any{"rules": json.RawMessage(activeRules)}, "after": map[string]any{"rules": json.RawMessage(raw)}}
		if err := logChangeTx(r.Context(), tx, "source_rule/"+id, "system", activeVersion, maxVersion+1, diff, json.RawMessage(valRaw), nil); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(r.Context(), `UPDATE config_state SET version=version+1,updated_at=now()`); err != nil {
			return nil, err
		}
		return map[string]any{"source_id": id, "version": maxVersion + 1, "previous_version": activeVersion, "rules": newRules, "validation": validation}, nil
	})
}

func (s *Server) rollbackRules(w http.ResponseWriter, r *http.Request, id string) error {
	if !validID(id) {
		return fail(422, "来源 ID 无效")
	}
	if _, _, _, err := s.loadWebSource(r, id); err != nil {
		return err
	}
	return s.mutate(w, r, map[string]string{"id": id}, 200, func(tx *sql.Tx) (any, error) {
		var active int
		if err := tx.QueryRowContext(r.Context(), `SELECT version FROM source_rule WHERE source_id=$1 AND active ORDER BY version DESC LIMIT 1`, id).Scan(&active); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, fail(409, "没有可回滚的规则")
			}
			return nil, err
		}
		var target int
		var rules []byte
		err := tx.QueryRowContext(r.Context(), `SELECT version,rules FROM source_rule WHERE source_id=$1 AND version<$2 ORDER BY version DESC LIMIT 1`, id, active).Scan(&target, &rules)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fail(409, "没有更早的规则版本")
		}
		if err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(r.Context(), `UPDATE source_rule SET active=false WHERE source_id=$1 AND active`, id); err != nil {
			return nil, err
		}
		var activeRules []byte
		_ = tx.QueryRowContext(r.Context(), `SELECT rules FROM source_rule WHERE source_id=$1 AND version=$2`, id, active).Scan(&activeRules)
		if _, err := tx.ExecContext(r.Context(), `UPDATE source_rule SET active=true WHERE source_id=$1 AND version=$2`, id, target); err != nil {
			return nil, err
		}
		diff := map[string]any{"before": map[string]any{"rules": json.RawMessage(activeRules)}, "after": map[string]any{"rules": json.RawMessage(rules)}}
		if err := logChangeTx(r.Context(), tx, "source_rule/"+id, "admin", active, target, diff, map[string]any{"source": "manual_rollback"}, nil); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(r.Context(), `UPDATE config_state SET version=version+1,updated_at=now()`); err != nil {
			return nil, err
		}
		return map[string]any{"source_id": id, "version": target, "rules": json.RawMessage(rules)}, nil
	})
}

func (s *Server) listCandidates(w http.ResponseWriter, r *http.Request) error {
	topic := r.URL.Query().Get("topic_id")
	if topic != "" && !validID(topic) {
		return fail(422, "主题 ID 无效")
	}
	return s.list(w, r, `SELECT row_to_json(x) FROM (SELECT c.id,c.topic_id,t.name AS topic_name,c.url,c.title,c.reason,c.sample_links,c.provider,c.query,c.state,c.revision,c.created_at FROM source_candidate c JOIN topic t ON t.id=c.topic_id WHERE ($1='' OR c.topic_id::text=$1) ORDER BY c.created_at DESC) x`, topic)
}

func (s *Server) editCandidate(w http.ResponseWriter, r *http.Request, id string) error {
	if !validID(id) {
		return fail(422, "候选 ID 无效")
	}
	v, err := rev(r)
	if err != nil {
		return err
	}
	var in struct {
		State string `json:"state"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	if in.State != "pending" && in.State != "dismissed" {
		return fail(422, "候选状态无效")
	}
	res, err := s.DB.ExecContext(r.Context(), `UPDATE source_candidate SET state=$1,revision=revision+1 WHERE id=$2 AND revision=$3`, in.State, id, v)
	if err := checkRows(res, err); err != nil {
		return err
	}
	write(w, 200, map[string]any{"id": id, "state": in.State, "revision": v + 1})
	return nil
}

func (s *Server) subscribeCandidate(w http.ResponseWriter, r *http.Request, id string) error {
	if !validID(id) {
		return fail(422, "候选 ID 无效")
	}
	var in struct {
		Days *int `json:"initial_days"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	days := 7
	if in.Days != nil {
		days = *in.Days
	}
	if days < 0 || days > 365 {
		return fail(422, "回溯天数须为 0–365")
	}
	var topicID, candidateURL, state string
	if err := s.DB.QueryRowContext(r.Context(), `SELECT topic_id,url,state FROM source_candidate WHERE id=$1`, id).Scan(&topicID, &candidateURL, &state); err != nil {
		return err
	}
	engine := s.collectorEngine()
	connector, address, rules, keys := "", "", json.RawMessage(nil), []string{}
	if feedURL, err := engine.DiscoverFeed(r.Context(), candidateURL); err == nil {
		if page, fetchErr := engine.Fetch(r.Context(), collector.Request{Connector: "rss", URL: feedURL, Limit: 30}); fetchErr == nil && len(page.Items) > 0 {
			connector, address = "rss", feedURL
			for _, item := range page.Items {
				keys = append(keys, item.Key)
			}
		}
	}
	if connector == "" {
		page, err := engine.Fetch(r.Context(), collector.Request{Connector: "web", URL: candidateURL, Limit: 30})
		if err != nil || len(page.Items) == 0 {
			return fail(422, "候选来源试采失败，无法订阅")
		}
		connector, address, rules = "web", candidateURL, page.Rules
		for _, item := range page.Items {
			keys = append(keys, item.Key)
		}
	}
	return s.mutate(w, r, in, 201, func(tx *sql.Tx) (any, error) {
		var currentState string
		if err := tx.QueryRowContext(r.Context(), `SELECT state FROM source_candidate WHERE id=$1 FOR UPDATE`, id).Scan(&currentState); err != nil {
			return nil, err
		}
		if currentState == "subscribed" {
			return nil, fail(409, "候选来源已订阅")
		}
		out, err := s.createSubscriptionTx(r, tx, topicID, connector, address, rules, days, keys)
		if err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(r.Context(), `UPDATE source_candidate SET state='subscribed',revision=revision+1 WHERE id=$1`, id); err != nil {
			return nil, err
		}
		return out, nil
	})
}
