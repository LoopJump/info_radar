package model

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"os"
	"strings"
	"time"
)

type Completer interface {
	Complete(context.Context, string, any) (Result, error)
}
type Prices struct {
	Note      string   `json:"note"`
	Currency  string   `json:"currency"`
	CacheHit  *float64 `json:"input_cache_hit_per_million"`
	CacheMiss *float64 `json:"input_cache_miss_per_million"`
	Output    *float64 `json:"output_per_million"`
	Source    string   `json:"source"`
	Effective string   `json:"effective_at"`
}

func LoadPrices(path string) (*Prices, error) {
	if path == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("price file unavailable")
	}
	var p Prices
	if json.Unmarshal(raw, &p) != nil || p.Currency == "" || p.Source == "" {
		return nil, errors.New("invalid price snapshot")
	}
	for _, v := range []*float64{p.CacheHit, p.CacheMiss, p.Output} {
		if v == nil || *v < 0 || math.IsNaN(*v) || math.IsInf(*v, 0) {
			return nil, errors.New("invalid price snapshot")
		}
	}
	return &p, nil
}
func Cost(p *Prices, u *Usage) *float64 {
	if p == nil || u == nil || u.Prompt == nil || u.Completion == nil || u.CacheHit == nil || u.CacheMiss == nil {
		return nil
	}
	if *u.Prompt < 0 || *u.Completion < 0 || *u.CacheHit < 0 || *u.CacheMiss < 0 || *u.CacheHit+*u.CacheMiss != *u.Prompt {
		return nil
	}
	v := (float64(*u.CacheHit)**p.CacheHit + float64(*u.CacheMiss)**p.CacheMiss + float64(*u.Completion)**p.Output) / 1e6
	return &v
}

type Gateway struct {
	Slots       chan struct{}
	DB          *sql.DB
	Client      Completer
	Model       string
	Prices      *Prices
	UseRoutes   bool
	Targets     map[string]*Target
	DefaultTask string
}

type validationFailure struct{ err error }

func (e *validationFailure) Error() string { return e.err.Error() }

func (g *Gateway) resolveTargets(ctx context.Context, task string) ([]*Target, error) {
	if !g.UseRoutes || g.DB == nil {
		if g.Client == nil {
			return nil, ErrNotConfigured
		}
		return []*Target{{Provider: "deepseek", Model: g.Model, Client: g.Client, Prices: g.Prices}}, nil
	}
	var primary, fallback sql.NullString
	err := g.DB.QueryRowContext(ctx, `SELECT primary_provider,fallback_provider FROM model_route WHERE task=$1`, task).Scan(&primary, &fallback)
	if errors.Is(err, sql.ErrNoRows) {
		if g.Client != nil {
			return []*Target{{Provider: "deepseek", Model: g.Model, Client: g.Client, Prices: g.Prices}}, nil
		}
		return nil, errors.New("model_route_missing")
	}
	if err != nil {
		return nil, errors.New("model_route_lookup_failed")
	}
	ids := []string{}
	if primary.Valid && primary.String != "" {
		ids = append(ids, primary.String)
	}
	if fallback.Valid && fallback.String != "" && fallback.String != primary.String {
		ids = append(ids, fallback.String)
	}
	if len(ids) == 0 {
		if g.Client != nil {
			return []*Target{{Provider: "deepseek", Model: g.Model, Client: g.Client, Prices: g.Prices}}, nil
		}
		return nil, errors.New("model_route_missing")
	}
	targets := make([]*Target, 0, len(ids))
	var lastErr error
	for _, id := range ids {
		if g.Targets != nil {
			if t, ok := g.Targets[id]; ok && t != nil {
				targets = append(targets, t)
				continue
			}
		}
		t, lookupErr := ProviderTargetFromDB(ctx, g.DB, id)
		if lookupErr != nil {
			lastErr = lookupErr
			continue
		}
		targets = append(targets, t)
	}
	if len(targets) == 0 {
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, ErrNotConfigured
	}
	return targets, nil
}

func (g *Gateway) Call(ctx context.Context, runID, scope, task, instruction string, input any, validate func(json.RawMessage) error) (json.RawMessage, error) {
	targets, err := g.resolveTargets(ctx, task)
	if err != nil {
		return nil, err
	}
	baseInstruction := instruction
	var lastErr error
	for targetIndex, target := range targets {
		attempts := 2
		if targetIndex > 0 {
			attempts = 1
		}
		instruction := baseInstruction
		for attempt := 0; attempt < attempts; attempt++ {
			raw, callErr, validationErr := g.callOnce(ctx, runID, scope, task, target, instruction, input, validate)
			if callErr == nil && validationErr == nil {
				return raw, nil
			}
			if validationErr != nil {
				lastErr = validationErr
				instruction += " 上次响应未通过字段校验，请严格检查必填字段、取值范围和证据序号。"
				continue
			}
			lastErr = callErr
			break
		}
	}
	if lastErr != nil {
		var vf *validationFailure
		if errors.As(lastErr, &vf) {
			return nil, errors.New("model_schema_invalid")
		}
	}
	return nil, lastErr
}

func (g *Gateway) callOnce(ctx context.Context, runID, scope, task string, target *Target, instruction string, input any, validate func(json.RawMessage) error) (json.RawMessage, error, error) {
	var id string
	var price any
	var currency any
	if target.Prices != nil {
		b, _ := json.Marshal(target.Prices)
		price = string(b)
		currency = target.Prices.Currency
	}
	if err := g.DB.QueryRowContext(ctx, `INSERT INTO usage_call(run_id,scope,task,provider,model,status,price_snapshot,currency,template_version) VALUES($1,$2,$3,$4,$5,'pending',$6,$7,$8) RETURNING attempt_id`, runID, scope, task, target.Provider, target.Model, price, currency, TaskTemplateVersion(task)).Scan(&id); err != nil {
		return nil, errors.New("usage_register_failed"), nil
	}
	if g.Slots != nil {
		select {
		case g.Slots <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err(), nil
		}
	}
	result, callErr := target.Client.Complete(ctx, instruction, input)
	if g.Slots != nil {
		<-g.Slots
	}
	status := "succeeded"
	var validationErr error
	if callErr != nil {
		status = "failed"
		if strings.Contains(callErr.Error(), "usage unknown") {
			status = "unknown"
		}
	} else {
		if validateErr := validate(result.Content); validateErr != nil {
			status = "invalid_output"
			validationErr = &validationFailure{err: validateErr}
		}
	}
	var usage any
	if result.Usage != nil {
		b, _ := json.Marshal(result.Usage)
		usage = string(b)
	}
	model := result.Model
	if model == "" {
		model = target.Model
	}
	cost := Cost(target.Prices, result.Usage)
	saveCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	_, err := g.DB.ExecContext(saveCtx, `UPDATE usage_call SET status=$1,tokens=$2,latency_ms=$3,model=$4,cost=$5 WHERE attempt_id=$6`, status, usage, result.Latency.Milliseconds(), model, cost, id)
	cancel()
	if err != nil {
		return nil, errors.New("usage_save_failed"), nil
	}
	if callErr != nil {
		return nil, callErr, nil
	}
	if validationErr != nil {
		return nil, nil, validationErr
	}
	return result.Content, nil, nil
}
