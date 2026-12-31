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
	Slots  chan struct{}
	DB     *sql.DB
	Client Completer
	Model  string
	Prices *Prices
}

func (g *Gateway) Call(ctx context.Context, runID, scope, task, instruction string, input any, validate func(json.RawMessage) error) (json.RawMessage, error) {
	for attempt := 0; attempt < 2; attempt++ {
		var id string
		var price any
		var currency any
		if g.Prices != nil {
			b, _ := json.Marshal(g.Prices)
			price = string(b)
			currency = g.Prices.Currency
		}
		if err := g.DB.QueryRowContext(ctx, `INSERT INTO usage_call(run_id,scope,task,provider,model,status,price_snapshot,currency) VALUES($1,$2,$3,'deepseek',$4,'pending',$5,$6) RETURNING attempt_id`, runID, scope, task, g.Model, price, currency).Scan(&id); err != nil {
			return nil, errors.New("usage_register_failed")
		}
		if g.Slots != nil {
			select {
			case g.Slots <- struct{}{}:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		result, callErr := g.Client.Complete(ctx, instruction, input)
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
			validationErr = validate(result.Content)
			if validationErr != nil {
				status = "invalid_output"
			}
		}
		var usage any
		if result.Usage != nil {
			b, _ := json.Marshal(result.Usage)
			usage = string(b)
		}
		model := result.Model
		if model == "" {
			model = g.Model
		}
		cost := Cost(g.Prices, result.Usage)
		saveCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_, err := g.DB.ExecContext(saveCtx, `UPDATE usage_call SET status=$1,tokens=$2,latency_ms=$3,model=$4,cost=$5 WHERE attempt_id=$6`, status, usage, result.Latency.Milliseconds(), model, cost, id)
		cancel()
		if err != nil {
			return nil, errors.New("usage_save_failed")
		}
		if callErr != nil {
			return nil, callErr
		}
		if validationErr == nil {
			return result.Content, nil
		}
		instruction += " 上次响应未通过字段校验，请严格检查必填字段、取值范围和证据序号。"
	}
	return nil, errors.New("model_schema_invalid")
}
