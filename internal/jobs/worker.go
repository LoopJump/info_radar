package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"info-radar/internal/collector"
	"info-radar/internal/model"
	"info-radar/internal/search"
	"log"
	"math/rand"
	"sync"
	"time"
)

type Worker struct {
	DB      *sql.DB
	RSS     *collector.RSS
	Engine  *collector.Engine
	Search  *search.Registry
	Gateway *model.Gateway
}

func (w *Worker) collectorEngine() *collector.Engine {
	if w.Engine != nil {
		return w.Engine
	}
	if w.RSS != nil {
		return collector.NewEngineWithClient(w.RSS.Client)
	}
	return collector.NewEngine()
}

func (w *Worker) searchRegistry() *search.Registry {
	if w.Search != nil {
		return w.Search
	}
	return search.NewRegistryFromEnv()
}

type Run struct {
	ID, Topic, Kind string
	Params          json.RawMessage
	Fence           int64
	Attempt         int
}

var ErrLease = errors.New("lease_lost")

func (w *Worker) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ctx.Err() == nil {
				r, err := w.Claim(ctx)
				if err == nil {
					w.Execute(ctx, r)
					continue
				}
				if !errors.Is(err, sql.ErrNoRows) && ctx.Err() == nil {
					log.Print("worker claim unavailable")
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(2 * time.Second):
				}
			}
		}()
	}
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for ctx.Err() == nil {
		if err := w.Schedule(ctx); err != nil && ctx.Err() == nil {
			log.Print("scheduler unavailable")
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
	wg.Wait()
}
func (w *Worker) Schedule(ctx context.Context) error {
	tx, err := w.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT s.id,s.topic_id,s.kind,s.next_run_at,s.interval_minutes,s.timezone FROM schedule s LEFT JOIN topic t ON t.id=s.topic_id WHERE s.enabled AND (s.topic_id IS NULL OR t.enabled) AND s.next_run_at<=now() ORDER BY s.next_run_at FOR UPDATE OF s SKIP LOCKED LIMIT 100`)
	if err != nil {
		return err
	}
	type due struct {
		id      string
		topic   *string
		kind    string
		at      time.Time
		minutes int
		tz      string
	}
	list := []due{}
	for rows.Next() {
		var d due
		if err := rows.Scan(&d.id, &d.topic, &d.kind, &d.at, &d.minutes, &d.tz); err != nil {
			rows.Close()
			return err
		}
		list = append(list, d)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	now := time.Now()
	for _, d := range list {
		if _, err := tx.ExecContext(ctx, `INSERT INTO run(topic_id,kind,schedule_id,scheduled_at,trigger) VALUES($1,$2,$3,$4,'scheduled') ON CONFLICT(schedule_id,scheduled_at) DO NOTHING`, d.topic, d.kind, d.id, d.at); err != nil {
			return err
		}
		next := nextScheduleRun(now, d.at, d.minutes, d.tz, d.kind)
		if _, err := tx.ExecContext(ctx, `UPDATE schedule SET next_run_at=$1 WHERE id=$2`, next, d.id); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM feed_snapshot WHERE expires_at<now()`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM source_preview WHERE expires_at<now()`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE usage_call SET status='unknown' WHERE status='pending' AND called_at<now()-interval '5 minutes'`); err != nil {
		return err
	}
	return tx.Commit()
}

func nextScheduleRun(now, at time.Time, minutes int, tz, kind string) time.Time {
	if (kind == "top10" || kind == "brief") && minutes >= 1440 && minutes%1440 == 0 {
		loc, err := time.LoadLocation(tz)
		if err == nil {
			days := minutes / 1440
			base := at.In(loc)
			next := base
			for !next.After(now) {
				next = time.Date(next.Year(), next.Month(), next.Day()+days, next.Hour(), next.Minute(), next.Second(), next.Nanosecond(), loc)
			}
			return next
		}
	}
	interval := time.Duration(minutes) * time.Minute
	return at.Add((now.Sub(at)/interval + 1) * interval)
}
func (w *Worker) Claim(ctx context.Context) (Run, error) {
	var r Run
	tx, err := w.DB.BeginTx(ctx, nil)
	if err != nil {
		return r, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(72910402)`); err != nil {
		return r, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE run SET status='failed',error='worker_attempts_exhausted',finished_at=now() WHERE status='running' AND lease_until<now() AND attempt>=4`); err != nil {
		return r, err
	}
	err = tx.QueryRowContext(ctx, `SELECT r.id,coalesce(r.topic_id::text,''),r.kind,r.params FROM run r WHERE ((r.status='queued' AND r.available_at<=now()) OR (r.status='running' AND r.lease_until<now())) AND r.attempt<4 AND NOT EXISTS(SELECT 1 FROM run other WHERE other.id<>r.id AND other.topic_id IS NOT DISTINCT FROM r.topic_id AND other.status='running' AND other.lease_until>now()) ORDER BY r.available_at,r.id FOR UPDATE SKIP LOCKED LIMIT 1`).Scan(&r.ID, &r.Topic, &r.Kind, &r.Params)
	if err != nil {
		return r, err
	}
	if err := tx.QueryRowContext(ctx, `UPDATE run SET status='running',fencing_token=fencing_token+1,attempt=attempt+1,lease_until=now()+interval '90 seconds',error=NULL WHERE id=$1 RETURNING fencing_token,attempt`, r.ID).Scan(&r.Fence, &r.Attempt); err != nil {
		return r, err
	}
	return r, tx.Commit()
}
func Fence(ctx context.Context, tx *sql.Tx, r Run) error {
	var valid bool
	err := tx.QueryRowContext(ctx, `SELECT status='running' AND fencing_token=$2 AND lease_until>now() FROM run WHERE id=$1 FOR UPDATE`, r.ID, r.Fence).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return ErrLease
	}
	return nil
}
func (w *Worker) Execute(parent context.Context, r Run) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(30 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				res, err := w.DB.ExecContext(ctx, `UPDATE run SET lease_until=now()+interval '90 seconds' WHERE id=$1 AND fencing_token=$2 AND status='running' AND lease_until>now()`, r.ID, r.Fence)
				if err != nil {
					cancel()
					return
				}
				n, _ := res.RowsAffected()
				if n == 0 {
					cancel()
					return
				}
			}
		}
	}()
	var result any
	var err error
	switch r.Kind {
	case "topic_draft":
		result, err = w.draft(ctx, r)
	case "subscription":
		result, err = w.collect(ctx, r)
	case "backfill":
		result, err = w.backfill(ctx, r)
	case "search":
		result, err = w.runSearch(ctx, r, false)
	case "discovery":
		result, err = w.runSearch(ctx, r, true)
	case "deep_analysis":
		result, err = w.deepAnalysis(ctx, r)
	case "top10":
		result, err = w.deliver(ctx, r, "top10")
	case "brief":
		result, err = w.deliver(ctx, r, "brief")
	default:
		err = errors.New("unsupported_task")
	}
	if ctx.Err() == nil {
		w.finish(ctx, r, result, err)
	}
	cancel()
	<-done
}
func (w *Worker) draft(ctx context.Context, r Run) (any, error) {
	var p struct {
		Description string `json:"description"`
	}
	if json.Unmarshal(r.Params, &p) != nil {
		return nil, errors.New("invalid_task")
	}
	raw, err := w.Gateway.Call(ctx, r.ID, "shared", "topic_draft", "从描述提取 interests、exclude、questions，全部为字符串数组。仅返回这三个字段的 JSON；不确定内容放 questions，不自动生效。", p, model.ValidateDraft)
	return raw, err
}
func (w *Worker) finish(ctx context.Context, r Run, result any, runErr error) {
	tx, err := w.DB.BeginTx(ctx, nil)
	if err != nil {
		return
	}
	defer tx.Rollback()
	if Fence(ctx, tx, r) != nil {
		return
	}
	status := "succeeded"
	var msg any
	delay := 0
	retry := false
	if runErr != nil {
		status = "failed"
		msg = runErr.Error()
		if p, ok := runErr.(*partialError); ok {
			status = "partial"
			retry = p.Retry
		} else {
			retry = retryable(runErr)
		}
		if retry && r.Attempt < 4 {
			status = "queued"
			delay = []int{30, 120, 600}[r.Attempt-1] + rand.Intn(10)
			var advised interface{ RetryAfter() time.Duration }
			if errors.As(runErr, &advised) {
				if seconds := int(advised.RetryAfter().Seconds()) + 1; seconds > delay {
					delay = seconds
				}
			}
		}
	}
	raw, _ := json.Marshal(result)
	_, err = tx.ExecContext(ctx, `UPDATE run SET status=$1,error=$2,result=$3,lease_until=NULL,available_at=now()+($4::text||' seconds')::interval,finished_at=CASE WHEN $1='queued' THEN NULL ELSE now() END WHERE id=$5`, status, msg, string(raw), delay, r.ID)
	if err == nil {
		payload, _ := json.Marshal(map[string]any{"run_id": r.ID, "status": status, "kind": r.Kind, "topic_id": r.Topic})
		_, _ = tx.ExecContext(ctx, `INSERT INTO event_log(type,payload) VALUES('run.updated',$1)`, string(payload))
		if status == "succeeded" && (r.Kind == "subscription" || r.Kind == "backfill" || r.Kind == "search" || r.Kind == "deep_analysis") {
			_, _ = tx.ExecContext(ctx, `INSERT INTO event_log(type,payload) VALUES('feed.ready',$1)`, string(payload))
		}
		_ = tx.Commit()
	}
}

type partialError struct {
	Delay         time.Duration
	Failed, Total int
	Retry         bool
}

func (e *partialError) RetryAfter() time.Duration { return e.Delay }
func (e *partialError) Error() string {
	return fmt.Sprintf("%d/%d sources failed; inspect steps", e.Failed, e.Total)
}
func retryable(err error) bool {
	if err == nil {
		return false
	}
	var classified interface{ Retryable() bool }
	if errors.As(err, &classified) {
		return classified.Retryable()
	}
	text := err.Error()
	for _, s := range []string{"not configured", "HTTP status 401", "HTTP status 402", "HTTP status 403", "schema_invalid", "no_evidence", "invalid_feed", "invalid_rss", "unsupported_feed", "blocked_private", "source_http_4", "web_rules_unmatched", "invalid_web_rules", "search_provider_not_configured", "unsupported_connector"} {
		if contains(text, s) {
			return false
		}
	}
	return true
}
func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
