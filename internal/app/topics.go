package app

import (
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/lib/pq"
	"info-radar/internal/personal"
	"math"
	"net/http"
	"strings"
	"time"
)

type topicInput struct {
	Name              string             `json:"name"`
	Description       string             `json:"description"`
	Interests         []string           `json:"interests"`
	Exclude           []string           `json:"exclude"`
	Questions         []string           `json:"questions"`
	SearchMode        string             `json:"search_mode"`
	AllowedProviders  []string           `json:"allowed_providers"`
	SearchQueries     []string           `json:"search_queries"`
	SearchWindowDays  int                `json:"search_window_days"`
	Weights           map[string]float64 `json:"weights"`
	Interval          int                `json:"interval_minutes"`
	SearchInterval    int                `json:"search_interval_minutes"`
	SearchEnabled     *bool              `json:"search_enabled"`
	DiscoveryInterval int                `json:"discovery_interval_minutes"`
	DiscoveryEnabled  bool               `json:"discovery_enabled"`
}

var validSearchModes = map[string]bool{"off": true, "static": true, "dynamic": true, "multi_round": true}
var validWeightDims = map[string]bool{"relevance": true, "interest": true, "importance": true, "quality": true, "novelty": true, "freshness": true}

func normalizeStringList(in []string, max int) ([]string, error) {
	out := []string{}
	seen := map[string]bool{}
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		if len([]rune(s)) > 500 {
			return nil, errors.New("invalid_list_item")
		}
		seen[s] = true
		out = append(out, s)
		if len(out) > max {
			return nil, errors.New("too_many_items")
		}
	}
	return out, nil
}

func (s *Server) validateAllowedProviders(in []string) ([]string, error) {
	out, err := normalizeStringList(in, 20)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i] = strings.ToLower(out[i])
		if s.Search != nil {
			if _, ok := s.Search.Get(out[i]); !ok {
				return nil, errors.New("unknown_search_provider")
			}
		}
	}
	return out, nil
}

func validateWeights(w map[string]float64) error {
	if len(w) == 0 {
		return nil
	}
	sum := 0.0
	for k, v := range w {
		if !validWeightDims[k] || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 1000 {
			return errors.New("invalid_weights")
		}
		sum += v
	}
	if sum <= 0 {
		return errors.New("invalid_weights")
	}
	return nil
}

func validateTopicSearch(mode string, providers []string, window int) (string, []string, int, error) {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		mode = "off"
	}
	if !validSearchModes[mode] {
		return "", nil, 0, errors.New("invalid_search_mode")
	}
	if window == 0 {
		window = 7
	}
	if window < 1 || window > 365 {
		return "", nil, 0, errors.New("invalid_search_window")
	}
	return mode, providers, window, nil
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
	interests, err := normalizeStringList(in.Interests, 30)
	if err != nil {
		return fail(422, "关注方向无效")
	}
	exclude, err := normalizeStringList(in.Exclude, 30)
	if err != nil {
		return fail(422, "排除方向无效")
	}
	questions, err := normalizeStringList(in.Questions, 30)
	if err != nil {
		return fail(422, "待确认问题无效")
	}
	searchQueries, err := normalizeStringList(in.SearchQueries, 50)
	if err != nil {
		return fail(422, "搜索查询无效")
	}
	providers, err := s.validateAllowedProviders(in.AllowedProviders)
	if err != nil {
		return fail(422, "搜索服务无效")
	}
	mode, providers, window, err := validateTopicSearch(in.SearchMode, providers, in.SearchWindowDays)
	if err != nil {
		return fail(422, "搜索模式或时间窗无效")
	}
	if err := validateWeights(in.Weights); err != nil {
		return fail(422, "评分权重无效")
	}
	if in.SearchInterval == 0 {
		in.SearchInterval = 360
	}
	if in.SearchInterval < 1 || in.SearchInterval > 10080 {
		return fail(422, "搜索周期范围为 1–10080 分钟")
	}
	if in.DiscoveryInterval == 0 {
		in.DiscoveryInterval = 1440
	}
	if in.DiscoveryInterval < 1 || in.DiscoveryInterval > 10080 {
		return fail(422, "来源发现周期范围为 1–10080 分钟")
	}
	searchEnabled := mode != "off"
	if in.SearchEnabled != nil {
		searchEnabled = *in.SearchEnabled
	}
	configMap := map[string]any{
		"interests":          interests,
		"exclude":            exclude,
		"questions":          questions,
		"search_mode":        mode,
		"allowed_providers":  providers,
		"search_queries":     searchQueries,
		"search_window_days": window,
		"discovery_enabled":  in.DiscoveryEnabled,
		"discovery_interval": in.DiscoveryInterval,
		"search_interval":    in.SearchInterval,
	}
	if len(in.Weights) > 0 {
		configMap["weights"] = in.Weights
	}
	config, _ := json.Marshal(configMap)
	return s.mutate(w, r, in, 201, func(tx *sql.Tx) (any, error) {
		var id string
		err := tx.QueryRowContext(r.Context(), `INSERT INTO topic(name,description,config) VALUES($1,$2,$3) RETURNING id`, in.Name, in.Description, string(config)).Scan(&id)
		if err != nil {
			var pe *pq.Error
			if errors.As(err, &pe) && pe.Code == "23505" {
				return nil, fail(409, "主题名称已存在")
			}
			return nil, err
		}
		scope := "topic/" + id
		if _, err := tx.ExecContext(r.Context(), `INSERT INTO schedule(topic_id,scope,kind,interval_minutes,enabled,next_run_at) VALUES($1,$2,'subscription',$3,true,now()+($3::integer * interval '1 minute'))`, id, scope, in.Interval); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(r.Context(), `INSERT INTO schedule(topic_id,scope,kind,interval_minutes,enabled,next_run_at) VALUES($1,$2,'search',$3,$4,now()+($3::integer * interval '1 minute'))`, id, scope, in.SearchInterval, searchEnabled); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(r.Context(), `INSERT INTO schedule(topic_id,scope,kind,interval_minutes,enabled,next_run_at) VALUES($1,$2,'discovery',$3,$4,now()+($3::integer * interval '1 minute'))`, id, scope, in.DiscoveryInterval, in.DiscoveryEnabled); err != nil {
			return nil, err
		}
		nextDelivery := nextLocalMidnight("Asia/Shanghai", time.Now())
		for _, kind := range []string{"top10", "brief"} {
			if _, err := tx.ExecContext(r.Context(), `INSERT INTO schedule(topic_id,scope,kind,interval_minutes,timezone,enabled,next_run_at) VALUES($1,$2,$3,1440,'Asia/Shanghai',true,$4)`, id, scope, kind, nextDelivery); err != nil {
				return nil, err
			}
		}
		return queryJSON(tx, r, `SELECT row_to_json(t) FROM topic t WHERE id=$1`, id)
	})
}

type topicPatch struct {
	Enabled           *bool               `json:"enabled"`
	Name              *string             `json:"name"`
	Description       *string             `json:"description"`
	Interests         *[]string           `json:"interests"`
	Exclude           *[]string           `json:"exclude"`
	Questions         *[]string           `json:"questions"`
	SearchMode        *string             `json:"search_mode"`
	AllowedProviders  *[]string           `json:"allowed_providers"`
	SearchQueries     *[]string           `json:"search_queries"`
	SearchWindowDays  *int                `json:"search_window_days"`
	Weights           *map[string]float64 `json:"weights"`
	SearchInterval    *int                `json:"search_interval_minutes"`
	SearchEnabled     *bool               `json:"search_enabled"`
	DiscoveryInterval *int                `json:"discovery_interval_minutes"`
	DiscoveryEnabled  *bool               `json:"discovery_enabled"`
}

func (s *Server) editTopic(w http.ResponseWriter, r *http.Request, id string) error {
	v, err := rev(r)
	if err != nil {
		return err
	}
	var in topicPatch
	if err := decode(r, &in); err != nil {
		return err
	}
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var name, description string
	var configRaw []byte
	var enabled bool
	var revision int64
	err = tx.QueryRowContext(r.Context(), `SELECT name,description,config,enabled,revision FROM topic WHERE id=$1 FOR UPDATE`, id).Scan(&name, &description, &configRaw, &enabled, &revision)
	if err != nil {
		return err
	}
	if revision != v {
		return fail(412, "主题已更新，请刷新后重试")
	}
	cfg := map[string]any{}
	if len(configRaw) > 0 {
		_ = json.Unmarshal(configRaw, &cfg)
	}
	if in.Name != nil {
		name = strings.TrimSpace(*in.Name)
		if name == "" || len([]rune(name)) > 80 {
			return fail(422, "主题名称无效")
		}
	}
	if in.Description != nil {
		if len(*in.Description) > 10000 {
			return fail(422, "主题描述过长")
		}
		description = *in.Description
	}
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	if in.Interests != nil {
		list, err := normalizeStringList(*in.Interests, 30)
		if err != nil {
			return fail(422, "关注方向无效")
		}
		cfg["interests"] = list
	}
	if in.Exclude != nil {
		list, err := normalizeStringList(*in.Exclude, 30)
		if err != nil {
			return fail(422, "排除方向无效")
		}
		cfg["exclude"] = list
	}
	if in.Questions != nil {
		list, err := normalizeStringList(*in.Questions, 30)
		if err != nil {
			return fail(422, "待确认问题无效")
		}
		cfg["questions"] = list
	}
	if in.SearchQueries != nil {
		list, err := normalizeStringList(*in.SearchQueries, 50)
		if err != nil {
			return fail(422, "搜索查询无效")
		}
		cfg["search_queries"] = list
	}
	if in.AllowedProviders != nil {
		list, err := s.validateAllowedProviders(*in.AllowedProviders)
		if err != nil {
			return fail(422, "搜索服务无效")
		}
		cfg["allowed_providers"] = list
	}
	mode := stringValue(cfg["search_mode"])
	if in.SearchMode != nil {
		mode = *in.SearchMode
	}
	window := intValue(cfg["search_window_days"])
	if in.SearchWindowDays != nil {
		window = *in.SearchWindowDays
	}
	mode, _, window, err = validateTopicSearch(mode, nil, window)
	if err != nil {
		return fail(422, "搜索模式或时间窗无效")
	}
	cfg["search_mode"] = mode
	cfg["search_window_days"] = window
	if in.Weights != nil {
		if err := validateWeights(*in.Weights); err != nil {
			return fail(422, "评分权重无效")
		}
		if len(*in.Weights) == 0 {
			delete(cfg, "weights")
		} else {
			cfg["weights"] = *in.Weights
		}
	}
	if in.DiscoveryEnabled != nil {
		cfg["discovery_enabled"] = *in.DiscoveryEnabled
	}
	if in.DiscoveryInterval != nil {
		if *in.DiscoveryInterval < 1 || *in.DiscoveryInterval > 10080 {
			return fail(422, "来源发现周期无效")
		}
		cfg["discovery_interval"] = *in.DiscoveryInterval
	}
	if in.SearchInterval != nil {
		if *in.SearchInterval < 1 || *in.SearchInterval > 10080 {
			return fail(422, "搜索周期无效")
		}
		cfg["search_interval"] = *in.SearchInterval
	}
	config, _ := json.Marshal(cfg)
	_, err = tx.ExecContext(r.Context(), `UPDATE topic SET name=$1,description=$2,config=$3,enabled=$4,revision=revision+1 WHERE id=$5`, name, description, string(config), enabled, id)
	if err != nil {
		var pe *pq.Error
		if errors.As(err, &pe) && pe.Code == "23505" {
			return fail(409, "主题名称已存在")
		}
		return err
	}
	if in.SearchEnabled != nil || in.SearchInterval != nil {
		interval := intValue(cfg["search_interval"])
		if interval < 1 {
			interval = 360
		}
		if in.SearchInterval != nil {
			interval = *in.SearchInterval
		}
		searchEnabled := mode != "off"
		if in.SearchEnabled != nil {
			searchEnabled = *in.SearchEnabled
		}
		if _, err := tx.ExecContext(r.Context(), `UPDATE schedule SET interval_minutes=$1,enabled=$2,next_run_at=now()+($1::integer * interval '1 minute'),revision=revision+1 WHERE topic_id=$3 AND kind='search'`, interval, searchEnabled, id); err != nil {
			return err
		}
	} else if in.SearchMode != nil {
		searchEnabled := mode != "off"
		if _, err := tx.ExecContext(r.Context(), `UPDATE schedule SET enabled=$1,revision=revision+1 WHERE topic_id=$2 AND kind='search'`, searchEnabled, id); err != nil {
			return err
		}
	}
	if in.DiscoveryEnabled != nil || in.DiscoveryInterval != nil {
		interval := intValue(cfg["discovery_interval"])
		if interval < 1 {
			interval = 1440
		}
		if in.DiscoveryInterval != nil {
			interval = *in.DiscoveryInterval
		}
		discoveryEnabled := boolValue(cfg["discovery_enabled"])
		if in.DiscoveryEnabled != nil {
			discoveryEnabled = *in.DiscoveryEnabled
		}
		if _, err := tx.ExecContext(r.Context(), `UPDATE schedule SET interval_minutes=$1,enabled=$2,next_run_at=now()+($1::integer * interval '1 minute'),revision=revision+1 WHERE topic_id=$3 AND kind='discovery'`, interval, discoveryEnabled, id); err != nil {
			return err
		}
	}
	if in.Weights != nil {
		if err := personal.RescoreAll(r.Context(), tx); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	write(w, 200, map[string]any{"id": id, "revision": v + 1, "enabled": enabled, "config": cfg, "name": name, "description": description})
	return nil
}

func stringValue(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}
func intValue(v any) int {
	if f, ok := v.(float64); ok {
		return int(f)
	}
	return 0
}
func boolValue(v any) bool {
	if b, ok := v.(bool); ok {
		return b
	}
	return false
}

func nextLocalMidnight(tz string, now time.Time) time.Time {
	loc, err := time.LoadLocation(tz)
	if err != nil {
		loc = time.UTC
	}
	local := now.In(loc)
	return time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, loc)
}
