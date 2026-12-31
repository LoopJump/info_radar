package backup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"info-radar/internal/store"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	_ "github.com/lib/pq"
)

var CountTables = []string{
	"topic", "source", "topic_source", "schedule", "run", "run_step", "article", "occurrence",
	"topic_article", "reading_state", "feedback", "edition", "edition_version", "edition_item",
	"usage_call", "change_log", "provider", "model_route", "event_log",
}

type Manifest struct {
	Format           string         `json:"format"`
	CreatedAt        time.Time      `json:"created_at"`
	MigrationVersion int            `json:"migration_version"`
	SourceDatabase   string         `json:"source_database"`
	Counts           map[string]int `json:"counts"`
	SHA256           string         `json:"sha256"`
}

type Report struct {
	Format              string         `json:"format"`
	RestoredAt          time.Time      `json:"restored_at"`
	MigrationVersion    int            `json:"migration_version"`
	Counts              map[string]int `json:"counts"`
	SessionsRevoked     int64          `json:"sessions_revoked"`
	SchedulesPaused     int64          `json:"schedules_paused"`
	CancelledRuns       int64          `json:"cancelled_runs"`
	SavedArticles       int            `json:"saved_articles"`
	Feedback            int            `json:"feedback"`
	Editions            int            `json:"editions"`
	LatestEdition       string         `json:"latest_edition"`
	Subscriptions       int            `json:"subscriptions"`
	Checkpointed        int            `json:"checkpointed_subscriptions"`
	NextRunAt           *time.Time     `json:"next_run_at"`
	Verified            bool           `json:"verified"`
	VerificationMessage string         `json:"verification_message"`
}

func ManifestPath(output string) string { return output + ".manifest.json" }

func splitDSN(dsn string) (safeDSN, dbName string, env []string, err error) {
	u, parseErr := url.Parse(dsn)
	if parseErr != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		return dsn, "", nil, nil
	}
	if u.User != nil {
		username := u.User.Username()
		if password, ok := u.User.Password(); ok && password != "" {
			env = append(env, "PGPASSWORD="+password)
		}
		u.User = url.User(username)
	}
	dbName = strings.TrimPrefix(u.Path, "/")
	return u.String(), dbName, env, nil
}

func queryCounts(ctx context.Context, db *sql.DB, tables []string) (map[string]int, error) {
	counts := map[string]int{}
	for _, table := range tables {
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM `+table).Scan(&n); err != nil {
			return nil, err
		}
		counts[table] = n
	}
	return counts, nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func Create(ctx context.Context, db *sql.DB, dsn, output string) (*Manifest, error) {
	if strings.TrimSpace(output) == "" {
		return nil, errors.New("output path is required")
	}
	safeDSN, dbName, env, err := splitDSN(dsn)
	if err != nil {
		return nil, err
	}
	var migrationVersion int
	if err := db.QueryRowContext(ctx, `SELECT coalesce(max(version),0) FROM schema_migrations`).Scan(&migrationVersion); err != nil {
		return nil, fmt.Errorf("read migration version: %w", err)
	}
	counts, err := queryCounts(ctx, db, CountTables)
	if err != nil {
		return nil, fmt.Errorf("read table counts: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(output), 0700); err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(output), ".radar-backup-*")
	if err != nil {
		return nil, err
	}
	tmpPath := tmp.Name()
	tmp.Close()
	defer os.Remove(tmpPath)
	cmd := exec.CommandContext(ctx, "pg_dump", "--format=custom", "--no-owner", "--no-privileges", "--dbname="+safeDSN, "--file="+tmpPath)
	cmd.Env = append(os.Environ(), env...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("pg_dump failed: %s", strings.TrimSpace(string(out)))
	}
	if err := os.Chmod(tmpPath, 0600); err != nil {
		return nil, err
	}
	if err := os.Rename(tmpPath, output); err != nil {
		return nil, err
	}
	checksum, err := fileSHA256(output)
	if err != nil {
		return nil, err
	}
	manifest := &Manifest{
		Format: "info-radar-pg-dump-custom-v1", CreatedAt: time.Now().UTC(), MigrationVersion: migrationVersion,
		SourceDatabase: dbName, Counts: counts, SHA256: checksum,
	}
	raw, _ := json.MarshalIndent(manifest, "", "  ")
	if err := os.WriteFile(ManifestPath(output), raw, 0600); err != nil {
		return nil, err
	}
	return manifest, nil
}

func Restore(ctx context.Context, input, manifestPath, targetDSN string) (*Report, error) {
	if strings.TrimSpace(input) == "" || strings.TrimSpace(targetDSN) == "" {
		return nil, errors.New("input and target-url are required")
	}
	if manifestPath == "" {
		manifestPath = ManifestPath(input)
	}
	rawManifest, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, errors.New("backup manifest unavailable; verify the backup file and manifest first")
	}
	var manifest Manifest
	if err := json.Unmarshal(rawManifest, &manifest); err != nil || manifest.Format != "info-radar-pg-dump-custom-v1" {
		return nil, errors.New("invalid backup manifest")
	}
	checksum, err := fileSHA256(input)
	if err != nil {
		return nil, err
	}
	if checksum != manifest.SHA256 {
		return nil, errors.New("backup checksum mismatch")
	}
	safeTarget, targetDB, env, err := splitDSN(targetDSN)
	if err != nil {
		return nil, err
	}
	if targetDB != "" && manifest.SourceDatabase != "" && targetDB == manifest.SourceDatabase {
		return nil, errors.New("target database must be an isolated database, not the source database")
	}
	cmd := exec.CommandContext(ctx, "pg_restore", "--clean", "--if-exists", "--no-owner", "--no-privileges", "--dbname="+safeTarget, input)
	cmd.Env = append(os.Environ(), env...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("pg_restore failed: %s", strings.TrimSpace(string(out)))
	}
	target, err := sql.Open("postgres", targetDSN)
	if err != nil {
		return nil, err
	}
	defer target.Close()
	if err := store.Migrate(target); err != nil {
		return nil, fmt.Errorf("target migration check failed: %w", err)
	}
	var migrationVersion int
	if err := target.QueryRowContext(ctx, `SELECT coalesce(max(version),0) FROM schema_migrations`).Scan(&migrationVersion); err != nil {
		return nil, err
	}
	if migrationVersion < manifest.MigrationVersion {
		return nil, errors.New("restored migration version is older than backup")
	}
	counts, err := queryCounts(ctx, target, CountTables)
	if err != nil {
		return nil, err
	}
	for table, want := range manifest.Counts {
		if got := counts[table]; got != want {
			return nil, fmt.Errorf("restored table %s count=%d want=%d", table, got, want)
		}
	}
	report := &Report{Format: "info-radar-restore-report-v1", RestoredAt: time.Now().UTC(), MigrationVersion: migrationVersion, Counts: counts}
	if err := target.QueryRowContext(ctx, `SELECT count(*) FROM reading_state WHERE saved_at IS NOT NULL`).Scan(&report.SavedArticles); err != nil {
		return nil, err
	}
	if err := target.QueryRowContext(ctx, `SELECT count(*) FROM feedback`).Scan(&report.Feedback); err != nil {
		return nil, err
	}
	if err := target.QueryRowContext(ctx, `SELECT count(*) FROM edition`).Scan(&report.Editions); err != nil {
		return nil, err
	}
	var latestKind, latestStatus string
	var latestVersion int
	err = target.QueryRowContext(ctx, `SELECT e.kind,ev.version,ev.status FROM edition e JOIN edition_version ev ON ev.edition_id=e.id AND ev.current ORDER BY e.window_end DESC LIMIT 1`).Scan(&latestKind, &latestVersion, &latestStatus)
	if err == nil {
		report.LatestEdition = fmt.Sprintf("%s v%d %s", latestKind, latestVersion, latestStatus)
	}
	if err := target.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER(WHERE initialized AND checkpoint IS NOT NULL AND checkpoint::text<>'{}') FROM topic_source`).Scan(&report.Subscriptions, &report.Checkpointed); err != nil {
		return nil, err
	}
	var nextRun sql.NullTime
	if err := target.QueryRowContext(ctx, `SELECT min(next_run_at) FROM schedule`).Scan(&nextRun); err == nil && nextRun.Valid {
		t := nextRun.Time
		report.NextRunAt = &t
	}
	tx, err := target.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `DELETE FROM auth_session`)
	if err != nil {
		return nil, err
	}
	report.SessionsRevoked, _ = res.RowsAffected()
	res, err = tx.ExecContext(ctx, `UPDATE run SET status='cancelled',error='restored_paused',lease_until=NULL,finished_at=now() WHERE status IN ('queued','running')`)
	if err != nil {
		return nil, err
	}
	report.CancelledRuns, _ = res.RowsAffected()
	res, err = tx.ExecContext(ctx, `UPDATE schedule SET enabled=false,revision=revision+1 WHERE enabled`)
	if err != nil {
		return nil, err
	}
	report.SchedulesPaused, _ = res.RowsAffected()
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	report.Verified = true
	report.VerificationMessage = "迁移版本、表记录数、收藏、反馈、旧版简报与订阅游标已核对；旧会话已撤销，计划与未完成任务已暂停"
	return report, nil
}
