package app

import (
	"context"
	"database/sql"
	"errors"
	"info-radar/internal/model"
	"net/http"
	"strings"
	"time"
)

func (s *Server) listProviders(w http.ResponseWriter, r *http.Request) error {
	rows, err := s.DB.QueryContext(r.Context(), `SELECT id,kind,label,model,credential_ref,endpoint_ref,price_ref,enabled,revision,updated_at FROM provider ORDER BY kind,id`)
	if err != nil {
		return err
	}
	items := []any{}
	for rows.Next() {
		var p model.Provider
		if err := rows.Scan(&p.ID, &p.Kind, &p.Label, &p.Model, &p.CredentialRef, &p.EndpointRef, &p.PriceRef, &p.Enabled, &p.Revision, &p.UpdatedAt); err != nil {
			rows.Close()
			return err
		}
		item := map[string]any{
			"id": p.ID, "kind": p.Kind, "label": p.Label, "model": p.Model,
			"credential_ref": p.CredentialRef, "endpoint_ref": p.EndpointRef, "price_ref": p.PriceRef,
			"enabled": p.Enabled, "revision": p.Revision, "updated_at": p.UpdatedAt,
			"configured": model.ProviderConfigured(p),
		}
		if p.Kind == "model" {
			item["data_sent"] = []string{"标题", "临时文本片段", "主题约束"}
			item["privacy"] = "正文仅在内存处理；凭证由部署环境注入，数据库仅保存引用；不保存原始请求或密钥。"
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	routes, err := s.loadProviderRoutes(r.Context())
	if err != nil {
		return err
	}
	searchProviders := []any{}
	if s.Search != nil {
		for _, name := range s.Search.Names() {
			p, _ := s.Search.Get(name)
			searchProviders = append(searchProviders, map[string]any{"id": name, "configured": p != nil && p.Configured()})
		}
	}
	write(w, 200, map[string]any{
		"items": items, "routes": routes, "tasks": model.ModelTasks,
		"search_providers": searchProviders,
	})
	return nil
}

func (s *Server) loadProviderRoutes(ctx context.Context) ([]model.Route, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT task,coalesce(primary_provider,''),coalesce(fallback_provider,''),revision FROM model_route ORDER BY task`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Route{}
	for rows.Next() {
		var rt model.Route
		if err := rows.Scan(&rt.Task, &rt.Primary, &rt.Fallback, &rt.Revision); err != nil {
			return nil, err
		}
		out = append(out, rt)
	}
	return out, rows.Err()
}

func (s *Server) updateProvider(w http.ResponseWriter, r *http.Request, id string) error {
	if !model.ProviderIDPattern.MatchString(id) {
		return fail(422, "Provider ID 无效")
	}
	v, err := rev(r)
	if err != nil {
		return err
	}
	var in struct {
		Label         *string           `json:"label"`
		Model         *string           `json:"model"`
		CredentialRef *string           `json:"credential_ref"`
		EndpointRef   *string           `json:"endpoint_ref"`
		PriceRef      *string           `json:"price_ref"`
		Enabled       *bool             `json:"enabled"`
		Routes        map[string]string `json:"routes"`
	}
	if err := decode(r, &in); err != nil {
		return err
	}
	for task, role := range in.Routes {
		if !validModelTask(task) {
			return fail(422, "未知模型任务")
		}
		if role != "" && role != "primary" && role != "fallback" {
			return fail(422, "路由角色无效")
		}
	}
	validateRef := func(ref *string, name string) error {
		if ref == nil {
			return nil
		}
		trimmed := strings.TrimSpace(*ref)
		if trimmed != "" && !model.ProviderRefPattern.MatchString(trimmed) {
			return fail(422, name+" 必须为环境变量别名（大写字母、数字、下划线），不能填写密钥内容")
		}
		*ref = trimmed
		return nil
	}
	if err := validateRef(in.CredentialRef, "credential_ref"); err != nil {
		return err
	}
	if err := validateRef(in.EndpointRef, "endpoint_ref"); err != nil {
		return err
	}
	if err := validateRef(in.PriceRef, "price_ref"); err != nil {
		return err
	}
	if in.Model != nil {
		m := strings.TrimSpace(*in.Model)
		if m == "" || len([]rune(m)) > 100 {
			return fail(422, "模型标识无效")
		}
		*in.Model = m
	}
	if in.Label != nil {
		l := strings.TrimSpace(*in.Label)
		if len([]rune(l)) > 100 {
			return fail(422, "别名过长")
		}
		*in.Label = l
	}
	return s.mutate(w, r, in, 200, func(tx *sql.Tx) (any, error) {
		var before model.Provider
		err := tx.QueryRowContext(r.Context(), `SELECT id,kind,label,model,credential_ref,endpoint_ref,price_ref,enabled,revision,updated_at FROM provider WHERE id=$1 FOR UPDATE`, id).Scan(&before.ID, &before.Kind, &before.Label, &before.Model, &before.CredentialRef, &before.EndpointRef, &before.PriceRef, &before.Enabled, &before.Revision, &before.UpdatedAt)
		if err != nil {
			return nil, err
		}
		if before.Revision != v {
			return nil, fail(412, "Provider 已更新，请刷新后重试")
		}
		after := before
		if in.Label != nil {
			after.Label = *in.Label
		}
		if in.Model != nil {
			after.Model = *in.Model
		}
		if in.CredentialRef != nil {
			after.CredentialRef = *in.CredentialRef
		}
		if in.EndpointRef != nil {
			after.EndpointRef = *in.EndpointRef
		}
		if in.PriceRef != nil {
			after.PriceRef = *in.PriceRef
		}
		if in.Enabled != nil {
			after.Enabled = *in.Enabled
		}
		if err := tx.QueryRowContext(r.Context(), `UPDATE provider SET label=$1,model=$2,credential_ref=$3,endpoint_ref=$4,price_ref=$5,enabled=$6,revision=revision+1,updated_at=now() WHERE id=$7 AND revision=$8 RETURNING revision,updated_at`, after.Label, after.Model, after.CredentialRef, after.EndpointRef, after.PriceRef, after.Enabled, id, v).Scan(&after.Revision, &after.UpdatedAt); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, fail(412, "Provider 已更新，请刷新后重试")
			}
			return nil, err
		}
		beforeRoutes, err := s.providerRoutesSnapshot(r, tx)
		if err != nil {
			return nil, err
		}
		for task, role := range in.Routes {
			var primary, fallback sql.NullString
			err := tx.QueryRowContext(r.Context(), `SELECT primary_provider,fallback_provider FROM model_route WHERE task=$1 FOR UPDATE`, task).Scan(&primary, &fallback)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
			newPrimary, newFallback := primary, fallback
			switch role {
			case "primary":
				if fallback.Valid && fallback.String == id {
					return nil, fail(422, "主模型与备用模型不能相同")
				}
				newPrimary = sql.NullString{String: id, Valid: true}
			case "fallback":
				if primary.Valid && primary.String == id {
					return nil, fail(422, "主模型与备用模型不能相同")
				}
				newFallback = sql.NullString{String: id, Valid: true}
			case "":
				if primary.Valid && primary.String == id {
					newPrimary = sql.NullString{}
				}
				if fallback.Valid && fallback.String == id {
					newFallback = sql.NullString{}
				}
			}
			if _, err := tx.ExecContext(r.Context(), `INSERT INTO model_route(task,primary_provider,fallback_provider) VALUES($1,NULLIF($2,''),NULLIF($3,'')) ON CONFLICT(task) DO UPDATE SET primary_provider=EXCLUDED.primary_provider,fallback_provider=EXCLUDED.fallback_provider,revision=model_route.revision+1,updated_at=now()`, task, newPrimary.String, newFallback.String); err != nil {
				return nil, err
			}
		}
		afterRoutes, err := s.providerRoutesSnapshot(r, tx)
		if err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(r.Context(), `UPDATE config_state SET version=version+1,updated_at=now()`); err != nil {
			return nil, err
		}
		diff := map[string]any{
			"before": map[string]any{"provider": providerSnapshot(before), "routes": beforeRoutes},
			"after":  map[string]any{"provider": providerSnapshot(after), "routes": afterRoutes},
		}
		if err := logChangeTx(r.Context(), tx, "provider/"+id, "admin", before.Revision, after.Revision, diff, map[string]any{"configured": model.ProviderConfigured(after)}, nil); err != nil {
			return nil, err
		}
		routes, err := s.loadProviderRoutesTx(r, tx)
		if err != nil {
			return nil, err
		}
		return map[string]any{"id": after.ID, "kind": after.Kind, "label": after.Label, "model": after.Model, "credential_ref": after.CredentialRef, "endpoint_ref": after.EndpointRef, "price_ref": after.PriceRef, "enabled": after.Enabled, "revision": after.Revision, "configured": model.ProviderConfigured(after), "routes": routes}, nil
	})
}

func validModelTask(task string) bool {
	for _, t := range model.ModelTasks {
		if t == task {
			return true
		}
	}
	return false
}

func providerSnapshot(p model.Provider) map[string]any {
	return map[string]any{"id": p.ID, "kind": p.Kind, "label": p.Label, "model": p.Model, "credential_ref": p.CredentialRef, "endpoint_ref": p.EndpointRef, "price_ref": p.PriceRef, "enabled": p.Enabled}
}

func (s *Server) providerRoutesSnapshot(r *http.Request, tx *sql.Tx) (map[string]map[string]string, error) {
	rows, err := tx.QueryContext(r.Context(), `SELECT task,coalesce(primary_provider,''),coalesce(fallback_provider,'') FROM model_route ORDER BY task`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]string{}
	for rows.Next() {
		var task, primary, fallback string
		if err := rows.Scan(&task, &primary, &fallback); err != nil {
			return nil, err
		}
		out[task] = map[string]string{"primary": primary, "fallback": fallback}
	}
	return out, rows.Err()
}

func (s *Server) loadProviderRoutesTx(r *http.Request, tx *sql.Tx) ([]model.Route, error) {
	rows, err := tx.QueryContext(r.Context(), `SELECT task,coalesce(primary_provider,''),coalesce(fallback_provider,''),revision FROM model_route ORDER BY task`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.Route{}
	for rows.Next() {
		var rt model.Route
		if err := rows.Scan(&rt.Task, &rt.Primary, &rt.Fallback, &rt.Revision); err != nil {
			return nil, err
		}
		out = append(out, rt)
	}
	return out, rows.Err()
}

func (s *Server) testProvider(w http.ResponseWriter, r *http.Request, id string) error {
	if !model.ProviderIDPattern.MatchString(id) {
		return fail(422, "Provider ID 无效")
	}
	var p model.Provider
	err := s.DB.QueryRowContext(r.Context(), `SELECT id,kind,label,model,credential_ref,endpoint_ref,price_ref,enabled,revision,updated_at FROM provider WHERE id=$1`, id).Scan(&p.ID, &p.Kind, &p.Label, &p.Model, &p.CredentialRef, &p.EndpointRef, &p.PriceRef, &p.Enabled, &p.Revision, &p.UpdatedAt)
	if err != nil {
		return err
	}
	if p.Kind != "model" {
		return fail(422, "仅模型服务支持连接测试")
	}
	if !model.ProviderConfigured(p) {
		return fail(422, "凭证引用未配置或文件不可读")
	}
	keyFile := model.ResolveEnvRef(p.CredentialRef)
	baseURL := ""
	if p.EndpointRef != "" {
		baseURL = model.ResolveEnvRef(p.EndpointRef)
	}
	client := model.NewOpenAICompatible(keyFile, p.Model, baseURL)
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if err := client.Probe(ctx); err != nil {
		return fail(422, "连接测试失败："+err.Error())
	}
	write(w, 200, map[string]any{"ok": true, "provider": p.ID, "model": p.Model, "checked_at": time.Now().UTC()})
	return nil
}
