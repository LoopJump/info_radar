package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"info-radar/internal/collector"
	"info-radar/internal/model"
	"net/http"
	"strings"
	"time"
)

type configQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type configData struct {
	Version       int                  `json:"version"`
	ExportedAt    time.Time            `json:"exported_at,omitempty"`
	Topics        []configTopic        `json:"topics"`
	Schedules     []configSchedule     `json:"schedules"`
	Subscriptions []configSubscription `json:"subscriptions"`
	Providers     []configProvider     `json:"providers"`
	Routes        []configRoute        `json:"routes"`
}

type configTopic struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Enabled     bool            `json:"enabled"`
	Config      json.RawMessage `json:"config"`
}

type configSchedule struct {
	Topic           string `json:"topic"`
	Kind            string `json:"kind"`
	Timezone        string `json:"timezone"`
	IntervalMinutes int    `json:"interval_minutes"`
	Enabled         bool   `json:"enabled"`
}

type configSubscription struct {
	Topic        string          `json:"topic"`
	Connector    string          `json:"connector"`
	URL          string          `json:"url"`
	Enabled      bool            `json:"enabled"`
	InitialDays  int             `json:"initial_days"`
	Rules        json.RawMessage `json:"rules,omitempty"`
	SourceConfig json.RawMessage `json:"source_config,omitempty"`
}

type configProvider struct {
	ID            string `json:"id"`
	Kind          string `json:"kind"`
	Label         string `json:"label"`
	Model         string `json:"model"`
	CredentialRef string `json:"credential_ref"`
	EndpointRef   string `json:"endpoint_ref"`
	PriceRef      string `json:"price_ref"`
	Enabled       bool   `json:"enabled"`
}

type configRoute struct {
	Task     string `json:"task"`
	Primary  string `json:"primary_provider"`
	Fallback string `json:"fallback_provider"`
}

type configPreview struct {
	ConfigVersion      int                         `json:"config_version"`
	Changes            map[string][]map[string]any `json:"changes"`
	Conflicts          []map[string]any            `json:"conflicts"`
	MissingRefs        []map[string]any            `json:"missing_refs"`
	Warnings           []string                    `json:"warnings"`
	NewSources         []string                    `json:"new_sources"`
	RequiresNewSources bool                        `json:"requires_new_sources"`
	Blocking           bool                        `json:"blocking"`
}

func decodeConfig(raw []byte) (configData, error) {
	var cfg configData
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return cfg, errors.New("invalid_config_json")
	}
	if cfg.Topics == nil {
		cfg.Topics = []configTopic{}
	}
	if cfg.Schedules == nil {
		cfg.Schedules = []configSchedule{}
	}
	if cfg.Subscriptions == nil {
		cfg.Subscriptions = []configSubscription{}
	}
	if cfg.Providers == nil {
		cfg.Providers = []configProvider{}
	}
	if cfg.Routes == nil {
		cfg.Routes = []configRoute{}
	}
	return cfg, nil
}

func loadConfigData(ctx context.Context, q configQueryer) (configData, error) {
	cfg := configData{Topics: []configTopic{}, Schedules: []configSchedule{}, Subscriptions: []configSubscription{}, Providers: []configProvider{}, Routes: []configRoute{}}
	rows, err := q.QueryContext(ctx, `SELECT name,description,enabled,config FROM topic ORDER BY created_at,id`)
	if err != nil {
		return cfg, err
	}
	for rows.Next() {
		var t configTopic
		var raw []byte
		if err := rows.Scan(&t.Name, &t.Description, &t.Enabled, &raw); err != nil {
			rows.Close()
			return cfg, err
		}
		t.Config = append(json.RawMessage(nil), raw...)
		cfg.Topics = append(cfg.Topics, t)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return cfg, err
	}
	rows.Close()

	rows, err = q.QueryContext(ctx, `SELECT coalesce(t.name,''),s.kind,s.timezone,s.interval_minutes,s.enabled FROM schedule s LEFT JOIN topic t ON t.id=s.topic_id ORDER BY s.scope,s.kind`)
	if err != nil {
		return cfg, err
	}
	for rows.Next() {
		var sc configSchedule
		if err := rows.Scan(&sc.Topic, &sc.Kind, &sc.Timezone, &sc.IntervalMinutes, &sc.Enabled); err != nil {
			rows.Close()
			return cfg, err
		}
		cfg.Schedules = append(cfg.Schedules, sc)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return cfg, err
	}
	rows.Close()

	rows, err = q.QueryContext(ctx, `SELECT t.name,s.connector,s.canonical_url,ts.enabled,ts.initial_days,coalesce(sr.rules,'null'::jsonb),coalesce(s.config,'{}'::jsonb)
		FROM topic_source ts JOIN topic t ON t.id=ts.topic_id JOIN source s ON s.id=ts.source_id
		LEFT JOIN LATERAL (SELECT rules FROM source_rule WHERE source_id=s.id AND active ORDER BY version DESC LIMIT 1) sr ON true
		ORDER BY t.name,s.connector,s.canonical_url`)
	if err != nil {
		return cfg, err
	}
	for rows.Next() {
		var sub configSubscription
		var rules, sourceConfig []byte
		if err := rows.Scan(&sub.Topic, &sub.Connector, &sub.URL, &sub.Enabled, &sub.InitialDays, &rules, &sourceConfig); err != nil {
			rows.Close()
			return cfg, err
		}
		if len(rules) > 0 && string(rules) != "null" {
			sub.Rules = append(json.RawMessage(nil), rules...)
		}
		if len(sourceConfig) > 0 && normalizeJSON(sourceConfig) != "{}" {
			sub.SourceConfig = append(json.RawMessage(nil), sourceConfig...)
		}
		cfg.Subscriptions = append(cfg.Subscriptions, sub)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return cfg, err
	}
	rows.Close()

	rows, err = q.QueryContext(ctx, `SELECT id,kind,label,model,credential_ref,endpoint_ref,price_ref,enabled FROM provider ORDER BY id`)
	if err != nil {
		return cfg, err
	}
	for rows.Next() {
		var p configProvider
		if err := rows.Scan(&p.ID, &p.Kind, &p.Label, &p.Model, &p.CredentialRef, &p.EndpointRef, &p.PriceRef, &p.Enabled); err != nil {
			rows.Close()
			return cfg, err
		}
		cfg.Providers = append(cfg.Providers, p)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return cfg, err
	}
	rows.Close()

	rows, err = q.QueryContext(ctx, `SELECT task,coalesce(primary_provider,''),coalesce(fallback_provider,'') FROM model_route ORDER BY task`)
	if err != nil {
		return cfg, err
	}
	for rows.Next() {
		var rt configRoute
		if err := rows.Scan(&rt.Task, &rt.Primary, &rt.Fallback); err != nil {
			rows.Close()
			return cfg, err
		}
		cfg.Routes = append(cfg.Routes, rt)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return cfg, err
	}
	rows.Close()
	return cfg, nil
}

func currentConfigVersion(ctx context.Context, q configQueryer) (int, error) {
	var v int
	err := q.QueryRowContext(ctx, `SELECT coalesce((SELECT version FROM config_state WHERE singleton),0)`).Scan(&v)
	return v, err
}

func (s *Server) exportConfig(w http.ResponseWriter, r *http.Request) error {
	cfg, err := loadConfigData(r.Context(), s.DB)
	if err != nil {
		return err
	}
	cfg.Version, err = currentConfigVersion(r.Context(), s.DB)
	if err != nil {
		return err
	}
	cfg.ExportedAt = time.Now().UTC()
	w.Header().Set("Content-Disposition", `attachment; filename="info-radar-config.json"`)
	write(w, 200, cfg)
	return nil
}

func (s *Server) analyzeConfig(ctx context.Context, q configQueryer, current, imported configData) (configPreview, error) {
	preview := configPreview{ConfigVersion: current.Version, Changes: map[string][]map[string]any{}, Conflicts: []map[string]any{}, MissingRefs: []map[string]any{}, Warnings: []string{}, NewSources: []string{}}
	currentTopics := map[string]configTopic{}
	for _, t := range current.Topics {
		currentTopics[t.Name] = t
	}
	currentSchedules := map[string]configSchedule{}
	for _, sc := range current.Schedules {
		currentSchedules[sc.Topic+"|"+sc.Kind] = sc
	}
	currentSubs := map[string]configSubscription{}
	for _, sub := range current.Subscriptions {
		currentSubs[sub.Topic+"|"+sub.Connector+"|"+sub.URL] = sub
	}
	currentProviders := map[string]configProvider{}
	for _, p := range current.Providers {
		currentProviders[p.ID] = p
	}
	currentRoutes := map[string]configRoute{}
	for _, rt := range current.Routes {
		currentRoutes[rt.Task] = rt
	}
	importedTopics := map[string]configTopic{}
	for _, t := range imported.Topics {
		name := strings.TrimSpace(t.Name)
		if name == "" || len([]rune(name)) > 80 {
			preview.Conflicts = append(preview.Conflicts, map[string]any{"type": "invalid_topic", "name": t.Name, "message": "主题名称无效"})
			preview.Blocking = true
			continue
		}
		if _, dup := importedTopics[name]; dup {
			preview.Conflicts = append(preview.Conflicts, map[string]any{"type": "duplicate_topic", "name": name, "message": "导入配置中主题名称重复"})
			preview.Blocking = true
		}
		if len([]rune(t.Description)) > 10000 {
			preview.Conflicts = append(preview.Conflicts, map[string]any{"type": "invalid_topic", "name": name, "message": "主题描述过长"})
			preview.Blocking = true
		}
		if len(t.Config) > 0 && string(t.Config) != "null" {
			var v any
			if json.Unmarshal(t.Config, &v) != nil {
				preview.Conflicts = append(preview.Conflicts, map[string]any{"type": "invalid_topic_config", "name": name, "message": "主题配置不是有效 JSON"})
				preview.Blocking = true
			}
		}
		importedTopics[name] = t
		if cur, ok := currentTopics[name]; !ok {
			preview.Changes["topics"] = append(preview.Changes["topics"], map[string]any{"action": "create", "name": name})
		} else if cur.Description != t.Description || cur.Enabled != t.Enabled || normalizeJSON(cur.Config) != normalizeJSON(t.Config) {
			preview.Changes["topics"] = append(preview.Changes["topics"], map[string]any{"action": "update", "name": name})
		}
	}
	importedProviders := map[string]configProvider{}
	configuredModelProviders := map[string]bool{}
	for _, p := range current.Providers {
		mp := model.Provider{ID: p.ID, Kind: p.Kind, Label: p.Label, Model: p.Model, CredentialRef: p.CredentialRef, EndpointRef: p.EndpointRef, PriceRef: p.PriceRef, Enabled: p.Enabled}
		if p.Kind == "model" && p.Enabled && model.ProviderConfigured(mp) {
			configuredModelProviders[p.ID] = true
		}
	}
	for _, p := range imported.Providers {
		if !model.ProviderIDPattern.MatchString(p.ID) {
			preview.Conflicts = append(preview.Conflicts, map[string]any{"type": "invalid_provider", "id": p.ID, "message": "Provider ID 无效"})
			preview.Blocking = true
			continue
		}
		if p.Kind != "model" && p.Kind != "search" {
			preview.Conflicts = append(preview.Conflicts, map[string]any{"type": "invalid_provider", "id": p.ID, "message": "Provider 类型无效"})
			preview.Blocking = true
		}
		if _, dup := importedProviders[p.ID]; dup {
			preview.Conflicts = append(preview.Conflicts, map[string]any{"type": "duplicate_provider", "id": p.ID, "message": "Provider ID 重复"})
			preview.Blocking = true
		}
		for _, ref := range []struct{ name, value string }{{"credential_ref", p.CredentialRef}, {"endpoint_ref", p.EndpointRef}, {"price_ref", p.PriceRef}} {
			if ref.value != "" && !model.ProviderRefPattern.MatchString(ref.value) {
				preview.Conflicts = append(preview.Conflicts, map[string]any{"type": "invalid_ref", "id": p.ID, "message": ref.name + " 必须为环境变量别名，不能包含密钥内容"})
				preview.Blocking = true
			}
		}
		mp := model.Provider{ID: p.ID, Kind: p.Kind, Label: p.Label, Model: p.Model, CredentialRef: p.CredentialRef, EndpointRef: p.EndpointRef, PriceRef: p.PriceRef, Enabled: p.Enabled}
		configured := model.ProviderConfigured(mp)
		if p.Kind == "model" && configured && p.Enabled {
			configuredModelProviders[p.ID] = true
		} else {
			delete(configuredModelProviders, p.ID)
		}
		if !configured {
			preview.Warnings = append(preview.Warnings, fmt.Sprintf("Provider %s 的凭证引用未配置，导入后将保持停用", p.ID))
		}
		importedProviders[p.ID] = p
		if cur, ok := currentProviders[p.ID]; !ok {
			preview.Changes["providers"] = append(preview.Changes["providers"], map[string]any{"action": "create", "id": p.ID, "configured": configured})
		} else if cur.Label != p.Label || cur.Model != p.Model || cur.CredentialRef != p.CredentialRef || cur.EndpointRef != p.EndpointRef || cur.PriceRef != p.PriceRef || cur.Enabled != p.Enabled {
			preview.Changes["providers"] = append(preview.Changes["providers"], map[string]any{"action": "update", "id": p.ID, "configured": configured})
		}
	}
	providerExists := func(id string) bool {
		if id == "" {
			return true
		}
		if _, ok := importedProviders[id]; ok {
			return true
		}
		_, ok := currentProviders[id]
		return ok
	}
	importedRoutes := map[string]bool{}
	for _, rt := range imported.Routes {
		if !validModelTask(rt.Task) {
			preview.Conflicts = append(preview.Conflicts, map[string]any{"type": "invalid_route", "task": rt.Task, "message": "未知模型任务"})
			preview.Blocking = true
			continue
		}
		if importedRoutes[rt.Task] {
			preview.Conflicts = append(preview.Conflicts, map[string]any{"type": "duplicate_route", "task": rt.Task, "message": "任务路由重复"})
			preview.Blocking = true
		}
		importedRoutes[rt.Task] = true
		if rt.Primary != "" && rt.Fallback != "" && rt.Primary == rt.Fallback {
			preview.Conflicts = append(preview.Conflicts, map[string]any{"type": "invalid_route", "task": rt.Task, "message": "主备模型不能相同"})
			preview.Blocking = true
		}
		if !providerExists(rt.Primary) {
			preview.MissingRefs = append(preview.MissingRefs, map[string]any{"type": "route_primary", "task": rt.Task, "provider": rt.Primary})
			preview.Blocking = true
		}
		if !providerExists(rt.Fallback) {
			preview.MissingRefs = append(preview.MissingRefs, map[string]any{"type": "route_fallback", "task": rt.Task, "provider": rt.Fallback})
			preview.Blocking = true
		}
		if cur, ok := currentRoutes[rt.Task]; !ok || cur.Primary != rt.Primary || cur.Fallback != rt.Fallback {
			preview.Changes["routes"] = append(preview.Changes["routes"], map[string]any{"action": "update", "task": rt.Task, "primary_provider": rt.Primary, "fallback_provider": rt.Fallback})
		}
	}
	importedSchedules := map[string]bool{}
	for _, sc := range imported.Schedules {
		key := sc.Topic + "|" + sc.Kind
		if importedSchedules[key] {
			preview.Conflicts = append(preview.Conflicts, map[string]any{"type": "duplicate_schedule", "topic": sc.Topic, "kind": sc.Kind, "message": "计划重复"})
			preview.Blocking = true
		}
		importedSchedules[key] = true
		if sc.Topic != "" {
			if _, ok := importedTopics[sc.Topic]; !ok {
				if _, ok := currentTopics[sc.Topic]; !ok {
					preview.MissingRefs = append(preview.MissingRefs, map[string]any{"type": "schedule_topic", "topic": sc.Topic, "kind": sc.Kind})
					preview.Blocking = true
				}
			}
		}
		if sc.Kind != "subscription" && sc.Kind != "search" && sc.Kind != "discovery" && sc.Kind != "top10" && sc.Kind != "brief" {
			preview.Conflicts = append(preview.Conflicts, map[string]any{"type": "invalid_schedule", "topic": sc.Topic, "kind": sc.Kind, "message": "计划类型无效"})
			preview.Blocking = true
		}
		if sc.IntervalMinutes < 1 || sc.IntervalMinutes > 10080 {
			preview.Conflicts = append(preview.Conflicts, map[string]any{"type": "invalid_schedule", "topic": sc.Topic, "kind": sc.Kind, "message": "计划周期无效"})
			preview.Blocking = true
		}
		if _, err := time.LoadLocation(sc.Timezone); err != nil {
			preview.Conflicts = append(preview.Conflicts, map[string]any{"type": "invalid_schedule", "topic": sc.Topic, "kind": sc.Kind, "message": "无效时区"})
			preview.Blocking = true
		}
		if cur, ok := currentSchedules[key]; !ok {
			preview.Changes["schedules"] = append(preview.Changes["schedules"], map[string]any{"action": "create", "topic": sc.Topic, "kind": sc.Kind})
		} else if cur.IntervalMinutes != sc.IntervalMinutes || cur.Timezone != sc.Timezone || cur.Enabled != sc.Enabled {
			preview.Changes["schedules"] = append(preview.Changes["schedules"], map[string]any{"action": "update", "topic": sc.Topic, "kind": sc.Kind})
		}
	}
	existingSources := map[string]bool{}
	rows, err := q.QueryContext(ctx, `SELECT connector,canonical_url FROM source WHERE scope_key=''`)
	if err != nil {
		return preview, err
	}
	for rows.Next() {
		var connector, canonical string
		if err := rows.Scan(&connector, &canonical); err != nil {
			rows.Close()
			return preview, err
		}
		existingSources[connector+"|"+canonical] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return preview, err
	}
	rows.Close()
	importedSubs := map[string]bool{}
	for _, sub := range imported.Subscriptions {
		key := sub.Topic + "|" + sub.Connector + "|" + sub.URL
		if importedSubs[key] {
			preview.Conflicts = append(preview.Conflicts, map[string]any{"type": "duplicate_subscription", "topic": sub.Topic, "url": sub.URL, "message": "订阅重复"})
			preview.Blocking = true
		}
		importedSubs[key] = true
		if _, ok := importedTopics[sub.Topic]; !ok {
			if _, ok := currentTopics[sub.Topic]; !ok {
				preview.MissingRefs = append(preview.MissingRefs, map[string]any{"type": "subscription_topic", "topic": sub.Topic, "url": sub.URL})
				preview.Blocking = true
			}
		}
		if !supportedConnectors[sub.Connector] {
			preview.Conflicts = append(preview.Conflicts, map[string]any{"type": "invalid_subscription", "topic": sub.Topic, "url": sub.URL, "message": "不支持的来源类型"})
			preview.Blocking = true
		}
		address, err := collector.Canonical(sub.URL)
		if err != nil {
			preview.Conflicts = append(preview.Conflicts, map[string]any{"type": "invalid_subscription", "topic": sub.Topic, "url": sub.URL, "message": "来源 URL 必须为公开 HTTP(S) 地址"})
			preview.Blocking = true
		} else {
			sub.URL = address
		}
		if sub.Connector == "web" && len(sub.Rules) > 0 && string(sub.Rules) != "null" {
			if _, err := collector.ValidateWebRules(sub.Rules); err != nil {
				preview.Conflicts = append(preview.Conflicts, map[string]any{"type": "invalid_rules", "topic": sub.Topic, "url": sub.URL, "message": "声明式规则无效"})
				preview.Blocking = true
			}
		}
		if sub.Connector == "web" && (len(sub.Rules) == 0 || string(sub.Rules) == "null") {
			preview.Conflicts = append(preview.Conflicts, map[string]any{"type": "invalid_rules", "topic": sub.Topic, "url": sub.URL, "message": "静态网页来源缺少声明式规则"})
			preview.Blocking = true
		}
		if sub.InitialDays < 0 || sub.InitialDays > 365 {
			preview.Conflicts = append(preview.Conflicts, map[string]any{"type": "invalid_subscription", "topic": sub.Topic, "url": sub.URL, "message": "初始回溯天数无效"})
			preview.Blocking = true
		}
		sourceKey := sub.Connector + "|" + sub.URL
		if !existingSources[sourceKey] {
			preview.NewSources = append(preview.NewSources, sub.Connector+" "+sub.URL)
			preview.Conflicts = append(preview.Conflicts, map[string]any{"type": "new_source", "topic": sub.Topic, "url": sub.URL, "message": "导入将新增外部来源，需要确认 allow_new_sources=true"})
		}
		cur, ok := currentSubs[key]
		if !ok {
			preview.Changes["subscriptions"] = append(preview.Changes["subscriptions"], map[string]any{"action": "create", "topic": sub.Topic, "url": sub.URL})
		} else if cur.Enabled != sub.Enabled || cur.InitialDays != sub.InitialDays || normalizeJSON(cur.Rules) != normalizeJSON(sub.Rules) || normalizeJSON(cur.SourceConfig) != normalizeJSON(sub.SourceConfig) {
			preview.Changes["subscriptions"] = append(preview.Changes["subscriptions"], map[string]any{"action": "update", "topic": sub.Topic, "url": sub.URL})
		}
	}
	if len(preview.NewSources) > 0 {
		preview.RequiresNewSources = true
	}
	if len(preview.Warnings) > 0 && len(configuredModelProviders) == 0 {
		preview.Warnings = append(preview.Warnings, "当前没有可用的模型 Provider，导入后相关计划将暂停")
	}
	return preview, nil
}

func (s *Server) previewConfigImport(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Config json.RawMessage `json:"config"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	if len(in.Config) == 0 || string(in.Config) == "null" {
		return fail(422, "请提供配置内容")
	}
	cfg, err := decodeConfig(in.Config)
	if err != nil {
		return fail(422, "配置 JSON 格式或字段无效")
	}
	current, err := loadConfigData(r.Context(), s.DB)
	if err != nil {
		return err
	}
	current.Version, err = currentConfigVersion(r.Context(), s.DB)
	if err != nil {
		return err
	}
	preview, err := s.analyzeConfig(r.Context(), s.DB, current, cfg)
	if err != nil {
		return err
	}
	previewRaw, _ := json.Marshal(preview)
	var id string
	var expires time.Time
	err = s.DB.QueryRowContext(r.Context(), `INSERT INTO config_import_preview(config,preview,config_version) VALUES($1,$2,$3) RETURNING id,expires_at`, string(in.Config), string(previewRaw), current.Version).Scan(&id, &expires)
	if err != nil {
		return err
	}
	write(w, 200, map[string]any{
		"preview_id": id, "config_version": current.Version, "expires_at": expires,
		"changes": preview.Changes, "conflicts": preview.Conflicts, "missing_refs": preview.MissingRefs,
		"warnings": preview.Warnings, "new_sources": preview.NewSources,
		"requires_new_sources": preview.RequiresNewSources, "blocking": preview.Blocking,
	})
	return nil
}

func (s *Server) commitConfigImport(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		PreviewID       string `json:"preview_id"`
		ConfigVersion   int    `json:"config_version"`
		Confirm         bool   `json:"confirm"`
		AllowNewSources bool   `json:"allow_new_sources"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	if !validID(in.PreviewID) {
		return fail(422, "导入预览 ID 无效")
	}
	if !in.Confirm {
		return fail(422, "请确认后再提交配置导入")
	}
	return s.mutate(w, r, in, 200, func(tx *sql.Tx) (any, error) {
		var cfgRaw, previewRaw []byte
		var version int
		err := tx.QueryRowContext(r.Context(), `SELECT config,preview,config_version FROM config_import_preview WHERE id=$1 AND expires_at>now() FOR UPDATE`, in.PreviewID).Scan(&cfgRaw, &previewRaw, &version)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fail(409, "导入预览已过期，请重新预览")
		}
		if err != nil {
			return nil, err
		}
		currentVersion, err := currentConfigVersion(r.Context(), tx)
		if err != nil {
			return nil, err
		}
		if in.ConfigVersion != currentVersion || version != currentVersion {
			return nil, fail(409, "配置版本已变化，请重新预览")
		}
		cfg, err := decodeConfig(cfgRaw)
		if err != nil {
			return nil, fail(422, "配置 JSON 格式或字段无效")
		}
		current, err := loadConfigData(r.Context(), tx)
		if err != nil {
			return nil, err
		}
		current.Version = currentVersion
		preview, err := s.analyzeConfig(r.Context(), tx, current, cfg)
		if err != nil {
			return nil, err
		}
		if preview.Blocking {
			return nil, fail(422, "导入配置存在冲突或缺失引用，请修正后重新预览")
		}
		if len(preview.NewSources) > 0 && !in.AllowNewSources {
			return nil, fail(409, "导入包含新增外部来源，请确认 allow_new_sources=true")
		}
		if err := s.applyConfigDataTx(r.Context(), tx, cfg, true); err != nil {
			return nil, err
		}
		newVersion := currentVersion + 1
		if _, err := tx.ExecContext(r.Context(), `UPDATE config_state SET version=$1,updated_at=now() WHERE singleton`, newVersion); err != nil {
			return nil, err
		}
		after, err := loadConfigData(r.Context(), tx)
		if err != nil {
			return nil, err
		}
		after.Version = newVersion
		diff := map[string]any{"before": current, "after": after}
		validation := map[string]any{"changes": preview.Changes, "warnings": preview.Warnings}
		if err := logChangeTx(r.Context(), tx, "config", "admin", currentVersion, newVersion, diff, validation, nil); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(r.Context(), `DELETE FROM config_import_preview WHERE id=$1`, in.PreviewID); err != nil {
			return nil, err
		}
		return map[string]any{"applied": true, "config_version": newVersion, "changes": preview.Changes, "warnings": preview.Warnings}, nil
	})
}

func (s *Server) topicSearchConfigured(cfgRaw json.RawMessage) bool {
	if s.Search == nil {
		return false
	}
	var cfg struct {
		SearchMode       string   `json:"search_mode"`
		AllowedProviders []string `json:"allowed_providers"`
	}
	_ = json.Unmarshal(cfgRaw, &cfg)
	if cfg.SearchMode == "off" {
		return false
	}
	for _, name := range cfg.AllowedProviders {
		if p, ok := s.Search.Get(strings.ToLower(name)); ok && p.Configured() {
			return true
		}
	}
	return false
}

func (s *Server) applyConfigDataTx(ctx context.Context, tx *sql.Tx, cfg configData, allowNewSources bool) error {
	for _, p := range cfg.Providers {
		mp := model.Provider{ID: p.ID, Kind: p.Kind, Label: p.Label, Model: p.Model, CredentialRef: p.CredentialRef, EndpointRef: p.EndpointRef, PriceRef: p.PriceRef, Enabled: p.Enabled}
		enabled := p.Enabled && model.ProviderConfigured(mp)
		if _, err := tx.ExecContext(ctx, `INSERT INTO provider(id,kind,label,model,credential_ref,endpoint_ref,price_ref,enabled) VALUES($1,$2,$3,$4,$5,$6,$7,$8)
			ON CONFLICT(id) DO UPDATE SET kind=EXCLUDED.kind,label=EXCLUDED.label,model=EXCLUDED.model,credential_ref=EXCLUDED.credential_ref,endpoint_ref=EXCLUDED.endpoint_ref,price_ref=EXCLUDED.price_ref,enabled=EXCLUDED.enabled,revision=provider.revision+1,updated_at=now()`,
			p.ID, p.Kind, p.Label, p.Model, p.CredentialRef, p.EndpointRef, p.PriceRef, enabled); err != nil {
			return err
		}
	}
	for _, rt := range cfg.Routes {
		if !validModelTask(rt.Task) {
			return fail(422, "未知模型任务")
		}
		for _, providerID := range []string{rt.Primary, rt.Fallback} {
			if providerID == "" {
				continue
			}
			var exists bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM provider WHERE id=$1)`, providerID).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				return fail(422, "路由引用了不存在的 Provider")
			}
		}
		if rt.Primary != "" && rt.Primary == rt.Fallback {
			return fail(422, "主备模型不能相同")
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO model_route(task,primary_provider,fallback_provider) VALUES($1,NULLIF($2,''),NULLIF($3,''))
			ON CONFLICT(task) DO UPDATE SET primary_provider=EXCLUDED.primary_provider,fallback_provider=EXCLUDED.fallback_provider,revision=model_route.revision+1,updated_at=now()`, rt.Task, rt.Primary, rt.Fallback); err != nil {
			return err
		}
	}
	for _, t := range cfg.Topics {
		configRaw := t.Config
		if len(configRaw) == 0 || string(configRaw) == "null" {
			configRaw = json.RawMessage(`{}`)
		}
		var id string
		err := tx.QueryRowContext(ctx, `SELECT id::text FROM topic WHERE name=$1`, t.Name).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			if err := tx.QueryRowContext(ctx, `INSERT INTO topic(name,description,config,enabled) VALUES($1,$2,$3,$4) RETURNING id`, t.Name, t.Description, string(configRaw), t.Enabled).Scan(&id); err != nil {
				return err
			}
		} else if err != nil {
			return err
		} else {
			if _, err := tx.ExecContext(ctx, `UPDATE topic SET description=$1,config=$2,enabled=$3,revision=revision+1 WHERE id=$4`, t.Description, string(configRaw), t.Enabled, id); err != nil {
				return err
			}
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,kind,model,credential_ref,endpoint_ref,price_ref,enabled FROM provider WHERE kind='model'`)
	if err != nil {
		return err
	}
	modelConfigured := false
	for rows.Next() {
		var p model.Provider
		if err := rows.Scan(&p.ID, &p.Kind, &p.Model, &p.CredentialRef, &p.EndpointRef, &p.PriceRef, &p.Enabled); err != nil {
			rows.Close()
			return err
		}
		if p.Enabled && model.ProviderConfigured(p) {
			modelConfigured = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	topicConfigs := map[string]json.RawMessage{}
	rows, err = tx.QueryContext(ctx, `SELECT id::text,config FROM topic`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id string
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			rows.Close()
			return err
		}
		topicConfigs[id] = append(json.RawMessage(nil), raw...)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, sc := range cfg.Schedules {
		var topicArg any
		scope := "global"
		if sc.Topic != "" {
			var id string
			if err := tx.QueryRowContext(ctx, `SELECT id::text FROM topic WHERE name=$1`, sc.Topic).Scan(&id); err != nil {
				return fail(422, "计划引用了不存在的主题")
			}
			topicArg = id
			scope = "topic/" + id
		}
		if _, err := time.LoadLocation(sc.Timezone); err != nil {
			return fail(422, "无效时区")
		}
		if sc.IntervalMinutes < 1 || sc.IntervalMinutes > 10080 {
			return fail(422, "计划周期无效")
		}
		enabled := sc.Enabled
		if !modelConfigured {
			enabled = false
		}
		if sc.Kind == "search" && sc.Topic != "" {
			if id, ok := topicArg.(string); ok && !s.topicSearchConfigured(topicConfigs[id]) {
				enabled = false
			}
		}
		next := time.Now().Add(time.Duration(sc.IntervalMinutes) * time.Minute)
		if (sc.Kind == "top10" || sc.Kind == "brief") && sc.IntervalMinutes%1440 == 0 {
			next = nextLocalMidnight(sc.Timezone, time.Now())
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schedule(topic_id,scope,kind,interval_minutes,timezone,enabled,next_run_at) VALUES($1,$2,$3,$4,$5,$6,$7)
			ON CONFLICT(scope,kind) DO UPDATE SET topic_id=EXCLUDED.topic_id,interval_minutes=EXCLUDED.interval_minutes,timezone=EXCLUDED.timezone,enabled=EXCLUDED.enabled,next_run_at=EXCLUDED.next_run_at,revision=schedule.revision+1`,
			topicArg, scope, sc.Kind, sc.IntervalMinutes, sc.Timezone, enabled, next); err != nil {
			return err
		}
	}
	for _, sub := range cfg.Subscriptions {
		var topicID string
		if err := tx.QueryRowContext(ctx, `SELECT id::text FROM topic WHERE name=$1`, sub.Topic).Scan(&topicID); err != nil {
			return fail(422, "订阅引用了不存在的主题")
		}
		if !supportedConnectors[sub.Connector] {
			return fail(422, "不支持的来源类型")
		}
		address, err := collector.Canonical(sub.URL)
		if err != nil {
			return fail(422, "来源 URL 无效")
		}
		var sourceID string
		err = tx.QueryRowContext(ctx, `SELECT id::text FROM source WHERE connector=$1 AND canonical_url=$2 AND scope_key=''`, sub.Connector, address).Scan(&sourceID)
		if errors.Is(err, sql.ErrNoRows) {
			if !allowNewSources {
				return fail(409, "导入包含新增外部来源，需要确认 allow_new_sources=true")
			}
			var configArg any
			if len(sub.SourceConfig) > 0 && string(sub.SourceConfig) != "null" {
				configArg = string(sub.SourceConfig)
			} else {
				configArg = "{}"
			}
			if err := tx.QueryRowContext(ctx, `INSERT INTO source(connector,canonical_url,scope_key,config) VALUES($1,$2,'',$3) RETURNING id`, sub.Connector, address, configArg).Scan(&sourceID); err != nil {
				return err
			}
		} else if err != nil {
			return err
		} else if len(sub.SourceConfig) > 0 && string(sub.SourceConfig) != "null" {
			if _, err := tx.ExecContext(ctx, `UPDATE source SET config=$1 WHERE id=$2`, string(sub.SourceConfig), sourceID); err != nil {
				return err
			}
		}
		if sub.Connector == "web" {
			if len(sub.Rules) == 0 || string(sub.Rules) == "null" {
				return fail(422, "静态网页来源缺少声明式规则")
			}
			if _, err := collector.ValidateWebRules(sub.Rules); err != nil {
				return fail(422, "声明式规则无效")
			}
			var activeVersion int
			var activeRules []byte
			err := tx.QueryRowContext(ctx, `SELECT version,rules FROM source_rule WHERE source_id=$1 AND active`, sourceID).Scan(&activeVersion, &activeRules)
			if errors.Is(err, sql.ErrNoRows) || (err == nil && normalizeJSON(activeRules) != normalizeJSON(sub.Rules)) {
				var maxVersion int
				if err := tx.QueryRowContext(ctx, `SELECT coalesce(max(version),0) FROM source_rule WHERE source_id=$1`, sourceID).Scan(&maxVersion); err != nil {
					return err
				}
				if activeVersion > 0 {
					if _, err := tx.ExecContext(ctx, `UPDATE source_rule SET active=false WHERE source_id=$1 AND active`, sourceID); err != nil {
						return err
					}
				}
				validation, _ := json.Marshal(map[string]any{"source": "config_import"})
				if _, err := tx.ExecContext(ctx, `INSERT INTO source_rule(source_id,version,rules,validation,active) VALUES($1,$2,$3,$4,true)`, sourceID, maxVersion+1, string(sub.Rules), string(validation)); err != nil {
					return err
				}
			} else if err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO topic_source(topic_id,source_id,initial_days,enabled) VALUES($1,$2,$3,$4)
			ON CONFLICT(topic_id,source_id) DO UPDATE SET initial_days=EXCLUDED.initial_days,enabled=EXCLUDED.enabled,revision=topic_source.revision+1`,
			topicID, sourceID, sub.InitialDays, sub.Enabled); err != nil {
			return err
		}
	}
	return nil
}
