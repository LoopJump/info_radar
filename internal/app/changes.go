package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"info-radar/internal/collector"
	"net/http"
	"strings"
)

func versionString(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func logChangeTx(ctx context.Context, tx *sql.Tx, target, actor string, beforeVersion, afterVersion any, diff, validation any, rollbackOf any) error {
	diffRaw, _ := json.Marshal(diff)
	validationRaw, _ := json.Marshal(validation)
	var before, after, rollback any
	if v := versionString(beforeVersion); v != "" {
		before = v
	}
	if v := versionString(afterVersion); v != "" {
		after = v
	}
	if rollbackOf != nil {
		if v := versionString(rollbackOf); v != "" && v != "<nil>" {
			rollback = v
		}
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO change_log(target,actor,before_version,after_version,diff,validation,rollback_of) VALUES($1,$2,$3,$4,$5,$6,$7)`,
		target, actor, before, after, string(diffRaw), string(validationRaw), rollback)
	return err
}

func (s *Server) listChanges(w http.ResponseWriter, r *http.Request) error {
	limit, err := intQuery(r, "limit", 50, 200)
	if err != nil {
		return err
	}
	return s.list(w, r, `SELECT row_to_json(x) FROM (SELECT id,target,actor,before_version,after_version,diff,validation,rollback_of,created_at FROM change_log ORDER BY created_at DESC,id DESC LIMIT $1) x`, limit)
}

func (s *Server) rollbackChange(w http.ResponseWriter, r *http.Request, id string) error {
	if !validID(id) {
		return fail(422, "变更 ID 无效")
	}
	return s.mutate(w, r, map[string]string{"id": id}, 200, func(tx *sql.Tx) (any, error) {
		var target string
		var diffRaw []byte
		err := tx.QueryRowContext(r.Context(), `SELECT target,diff FROM change_log WHERE id=$1`, id).Scan(&target, &diffRaw)
		if err != nil {
			return nil, err
		}
		var diff map[string]json.RawMessage
		if json.Unmarshal(diffRaw, &diff) != nil {
			return nil, fail(409, "变更记录缺少可回滚数据")
		}
		switch {
		case strings.HasPrefix(target, "source_rule/"):
			sourceID := strings.TrimPrefix(target, "source_rule/")
			if !validID(sourceID) {
				return nil, fail(422, "来源 ID 无效")
			}
			var before struct {
				Before struct {
					Rules json.RawMessage `json:"rules"`
				} `json:"before"`
			}
			if json.Unmarshal(diffRaw, &before) != nil || len(before.Before.Rules) == 0 || string(before.Before.Rules) == "null" {
				return nil, fail(409, "该变更没有可回滚的规则")
			}
			if _, err := collector.ValidateWebRules(before.Before.Rules); err != nil {
				return nil, fail(409, "回滚规则无效")
			}
			var activeVersion int
			var currentRules []byte
			err := tx.QueryRowContext(r.Context(), `SELECT version,rules FROM source_rule WHERE source_id=$1 AND active ORDER BY version DESC LIMIT 1`, sourceID).Scan(&activeVersion, &currentRules)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
			var maxVersion int
			if err := tx.QueryRowContext(r.Context(), `SELECT coalesce(max(version),0) FROM source_rule WHERE source_id=$1`, sourceID).Scan(&maxVersion); err != nil {
				return nil, err
			}
			if _, err := tx.ExecContext(r.Context(), `UPDATE source_rule SET active=false WHERE source_id=$1 AND active`, sourceID); err != nil {
				return nil, err
			}
			validation, _ := json.Marshal(map[string]any{"source": "change_rollback", "rollback_of": id})
			if _, err := tx.ExecContext(r.Context(), `INSERT INTO source_rule(source_id,version,rules,validation,active) VALUES($1,$2,$3,$4,true)`, sourceID, maxVersion+1, string(before.Before.Rules), string(validation)); err != nil {
				return nil, err
			}
			if _, err := tx.ExecContext(r.Context(), `UPDATE config_state SET version=version+1,updated_at=now()`); err != nil {
				return nil, err
			}
			diffNew := map[string]any{"before": map[string]any{"rules": json.RawMessage(currentRules)}, "after": map[string]any{"rules": before.Before.Rules}}
			if err := logChangeTx(r.Context(), tx, target, "admin", activeVersion, maxVersion+1, diffNew, validation, id); err != nil {
				return nil, err
			}
			return map[string]any{"rolled_back_change": id, "target": target, "source_id": sourceID, "version": maxVersion + 1, "rules": before.Before.Rules}, nil
		case strings.HasPrefix(target, "provider/"):
			providerID := strings.TrimPrefix(target, "provider/")
			var before struct {
				Before struct {
					Provider map[string]any               `json:"provider"`
					Routes   map[string]map[string]string `json:"routes"`
				} `json:"before"`
			}
			if json.Unmarshal(diffRaw, &before) != nil || before.Before.Provider == nil {
				return nil, fail(409, "该变更没有可回滚的 Provider 数据")
			}
			var currentRevision int64
			if err := tx.QueryRowContext(r.Context(), `SELECT revision FROM provider WHERE id=$1 FOR UPDATE`, providerID).Scan(&currentRevision); err != nil {
				return nil, err
			}
			getString := func(m map[string]any, key string) string {
				if v, ok := m[key].(string); ok {
					return v
				}
				return ""
			}
			getBool := func(m map[string]any, key string) bool {
				if v, ok := m[key].(bool); ok {
					return v
				}
				return false
			}
			p := before.Before.Provider
			label := getString(p, "label")
			modelName := getString(p, "model")
			credRef := getString(p, "credential_ref")
			endpointRef := getString(p, "endpoint_ref")
			priceRef := getString(p, "price_ref")
			enabled := getBool(p, "enabled")
			var newRevision int64
			if err := tx.QueryRowContext(r.Context(), `UPDATE provider SET label=$1,model=$2,credential_ref=$3,endpoint_ref=$4,price_ref=$5,enabled=$6,revision=revision+1,updated_at=now() WHERE id=$7 RETURNING revision`,
				label, modelName, credRef, endpointRef, priceRef, enabled, providerID).Scan(&newRevision); err != nil {
				return nil, err
			}
			for task, route := range before.Before.Routes {
				if !validModelTask(task) {
					continue
				}
				primary, fallback := route["primary"], route["fallback"]
				for _, ref := range []*string{&primary, &fallback} {
					if *ref == "" {
						continue
					}
					var exists bool
					if err := tx.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM provider WHERE id=$1)`, *ref).Scan(&exists); err != nil {
						return nil, err
					}
					if !exists {
						*ref = ""
					}
				}
				if primary != "" && primary == fallback {
					fallback = ""
				}
				if _, err := tx.ExecContext(r.Context(), `INSERT INTO model_route(task,primary_provider,fallback_provider) VALUES($1,NULLIF($2,''),NULLIF($3,''))
					ON CONFLICT(task) DO UPDATE SET primary_provider=EXCLUDED.primary_provider,fallback_provider=EXCLUDED.fallback_provider,revision=model_route.revision+1,updated_at=now()`, task, primary, fallback); err != nil {
					return nil, err
				}
			}
			if _, err := tx.ExecContext(r.Context(), `UPDATE config_state SET version=version+1,updated_at=now()`); err != nil {
				return nil, err
			}
			afterRoutes, _ := s.providerRoutesSnapshot(r, tx)
			diffNew := map[string]any{"before": map[string]any{"provider": p, "routes": before.Before.Routes}, "after": map[string]any{"provider": map[string]any{"id": providerID, "label": label, "model": modelName, "credential_ref": credRef, "endpoint_ref": endpointRef, "price_ref": priceRef, "enabled": enabled}, "routes": afterRoutes}}
			if err := logChangeTx(r.Context(), tx, target, "admin", currentRevision, newRevision, diffNew, map[string]any{"rollback_of": id}, id); err != nil {
				return nil, err
			}
			return map[string]any{"rolled_back_change": id, "target": target, "provider": providerID, "revision": newRevision}, nil
		case target == "config":
			var before struct {
				Before configData `json:"before"`
			}
			if json.Unmarshal(diffRaw, &before) != nil {
				return nil, fail(409, "该变更没有可回滚的配置快照")
			}
			currentVersion, err := currentConfigVersion(r.Context(), tx)
			if err != nil {
				return nil, err
			}
			current, err := loadConfigData(r.Context(), tx)
			if err != nil {
				return nil, err
			}
			current.Version = currentVersion
			if err := s.applyConfigDataTx(r.Context(), tx, before.Before, true); err != nil {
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
			diffNew := map[string]any{"before": current, "after": after}
			if err := logChangeTx(r.Context(), tx, "config", "admin", currentVersion, newVersion, diffNew, map[string]any{"rollback_of": id}, id); err != nil {
				return nil, err
			}
			return map[string]any{"rolled_back_change": id, "target": target, "config_version": newVersion}, nil
		default:
			return nil, fail(409, "该变更不支持回滚")
		}
	})
}
