package backup

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	_ "github.com/lib/pq"
	"info-radar/internal/store"
)

func openDB(t *testing.T, dsn string) *sql.DB {
	t.Helper()
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Ping(); err != nil {
		db.Close()
		t.Fatal(err)
	}
	return db
}

func TestBackupAndIsolatedRestore(t *testing.T) {
	sourceDSN := os.Getenv("BACKUP_TEST_SOURCE_URL")
	targetDSN := os.Getenv("BACKUP_TEST_TARGET_URL")
	if sourceDSN == "" || targetDSN == "" {
		t.Skip("BACKUP_TEST_SOURCE_URL and BACKUP_TEST_TARGET_URL are required for restore test")
	}
	ctx := context.Background()
	source := openDB(t, sourceDSN)
	defer source.Close()
	if _, err := source.Exec(`DROP SCHEMA public CASCADE; CREATE SCHEMA public`); err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(source); err != nil {
		t.Fatal(err)
	}
	target := openDB(t, targetDSN)
	defer target.Close()
	if _, err := target.Exec(`DROP SCHEMA public CASCADE; CREATE SCHEMA public`); err != nil {
		t.Fatal(err)
	}

	var topicID, sourceID, runID, articleID, editionID, versionID string
	if err := source.QueryRow(`INSERT INTO topic(name,description) VALUES('Restore Topic','restore check') RETURNING id`).Scan(&topicID); err != nil {
		t.Fatal(err)
	}
	if err := source.QueryRow(`INSERT INTO source(connector,canonical_url) VALUES('rss','https://example.org/feed.xml') RETURNING id`).Scan(&sourceID); err != nil {
		t.Fatal(err)
	}
	if _, err := source.Exec(`INSERT INTO topic_source(topic_id,source_id,checkpoint,initialized,last_success_at) VALUES($1,$2,'{"cursor":"abc"}',true,now())`, topicID, sourceID); err != nil {
		t.Fatal(err)
	}
	if _, err := source.Exec(`INSERT INTO schedule(topic_id,kind,interval_minutes,timezone,enabled,next_run_at) VALUES($1,'subscription',120,'Asia/Shanghai',true,now()+interval '2 hours')`, topicID); err != nil {
		t.Fatal(err)
	}
	if err := source.QueryRow(`INSERT INTO run(topic_id,kind,status,params,error) VALUES($1,'subscription','queued','{}','') RETURNING id`, topicID).Scan(&runID); err != nil {
		t.Fatal(err)
	}
	if _, err := source.Exec(`INSERT INTO run(topic_id,kind,status,params) VALUES($1,'subscription','queued','{}')`, topicID); err != nil {
		t.Fatal(err)
	}
	if _, err := source.Exec(`INSERT INTO run_step(run_id,source_id,status,count,error_code,duration_ms,diagnostics) VALUES($1,$2,'succeeded',1,'',12,'{"redacted":true}')`, runID, sourceID); err != nil {
		t.Fatal(err)
	}
	if err := source.QueryRow(`INSERT INTO article(canonical_url,title_original,title_zh,summary_zh) VALUES('https://example.org/a','Original Title','中文标题','摘要') RETURNING id`).Scan(&articleID); err != nil {
		t.Fatal(err)
	}
	if _, err := source.Exec(`INSERT INTO occurrence(article_id,source_id,external_key,original_url,run_id) VALUES($1,$2,'k1','https://example.org/a',$3)`, articleID, sourceID, runID); err != nil {
		t.Fatal(err)
	}
	if _, err := source.Exec(`INSERT INTO topic_article(topic_id,article_id,origin,rank_score,explanation,visibility,first_ready_at,scores,score_version) VALUES($1,$2,'subscription',88,'good','visible',now(),'{}','m3.v1')`, topicID, articleID); err != nil {
		t.Fatal(err)
	}
	if _, err := source.Exec(`INSERT INTO reading_state(article_id,state,saved_at) VALUES($1,'read',now())`, articleID); err != nil {
		t.Fatal(err)
	}
	if _, err := source.Exec(`INSERT INTO feedback(article_id,scope,action,reason,client_event_id) VALUES($1,'global','like','','backup-feedback-1')`, articleID); err != nil {
		t.Fatal(err)
	}
	if err := source.QueryRow(`INSERT INTO edition(scope,kind,window_start,window_end,timezone) VALUES('global','brief',now()-interval '1 day',now(),'Asia/Shanghai') RETURNING id`).Scan(&editionID); err != nil {
		t.Fatal(err)
	}
	if err := source.QueryRow(`INSERT INTO edition_version(edition_id,version,status,coverage,body,change_note,input_digest,current) VALUES($1,1,'published','{}','{"summary":"old brief"}','initial','digest-1',true) RETURNING id`, editionID).Scan(&versionID); err != nil {
		t.Fatal(err)
	}
	if _, err := source.Exec(`INSERT INTO edition_item(version_id,rank,article_id,citation_key,title_snapshot,source_url,score_snapshot) VALUES($1,1,$2,'A1','中文标题','https://example.org/a',88)`, versionID, articleID); err != nil {
		t.Fatal(err)
	}
	if _, err := source.Exec(`INSERT INTO auth_session(token_hash,csrf_token,expires_at) VALUES('hash-1','csrf-1',now()+interval '1 day')`); err != nil {
		t.Fatal(err)
	}

	output := filepath.Join(t.TempDir(), "radar-backup.dump")
	manifest, err := Create(ctx, source, sourceDSN, output)
	if err != nil {
		t.Fatal(err)
	}
	if manifest.MigrationVersion < 7 || manifest.Counts["topic"] != 1 || manifest.Counts["reading_state"] != 1 || manifest.Counts["feedback"] != 1 || manifest.Counts["edition"] != 1 || manifest.SHA256 == "" {
		t.Fatalf("manifest=%#v", manifest)
	}
	if info, err := os.Stat(output); err != nil || info.Size() == 0 || info.Mode().Perm()&0077 != 0 {
		t.Fatalf("backup file info=%v err=%v", info, err)
	}

	if _, err := Restore(ctx, output, "", sourceDSN); err == nil {
		t.Fatal("restore into source database must be rejected")
	}
	tampered := filepath.Join(t.TempDir(), "tampered.dump")
	raw, _ := os.ReadFile(output)
	raw[len(raw)-1] ^= 0xff
	if err := os.WriteFile(tampered, raw, 0600); err != nil {
		t.Fatal(err)
	}
	manifestRaw, _ := os.ReadFile(ManifestPath(output))
	if err := os.WriteFile(ManifestPath(tampered), manifestRaw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Restore(ctx, tampered, "", targetDSN); err == nil {
		t.Fatal("tampered backup must be rejected")
	}

	report, err := Restore(ctx, output, "", targetDSN)
	if err != nil {
		t.Fatal(err)
	}
	if !report.Verified || report.SavedArticles != 1 || report.Feedback != 1 || report.Editions != 1 || report.Subscriptions != 1 || report.Checkpointed != 1 || report.NextRunAt == nil || report.SessionsRevoked != 1 || report.CancelledRuns < 1 || report.SchedulesPaused < 1 {
		t.Fatalf("report=%#v", report)
	}
	if report.LatestEdition != "brief v1 published" {
		t.Fatalf("latest edition=%q", report.LatestEdition)
	}
	var saved bool
	if err := target.QueryRow(`SELECT saved_at IS NOT NULL FROM reading_state WHERE article_id=$1`, articleID).Scan(&saved); err != nil || !saved {
		t.Fatalf("restored reading state saved=%v err=%v", saved, err)
	}
	var checkpoint string
	if err := target.QueryRow(`SELECT checkpoint->>'cursor' FROM topic_source WHERE source_id=$1`, sourceID).Scan(&checkpoint); err != nil || checkpoint != "abc" {
		t.Fatalf("restored checkpoint=%q err=%v", checkpoint, err)
	}
	var body string
	if err := target.QueryRow(`SELECT body->>'summary' FROM edition_version WHERE id=$1`, versionID).Scan(&body); err != nil || body != "old brief" {
		t.Fatalf("restored edition body=%q err=%v", body, err)
	}
	var sessionCount, queuedRuns int
	target.QueryRow(`SELECT count(*) FROM auth_session`).Scan(&sessionCount)
	target.QueryRow(`SELECT count(*) FROM run WHERE status IN ('queued','running')`).Scan(&queuedRuns)
	if sessionCount != 0 || queuedRuns != 0 {
		t.Fatalf("restored sessions=%d queued=%d", sessionCount, queuedRuns)
	}
	var enabled bool
	target.QueryRow(`SELECT enabled FROM schedule WHERE topic_id=$1 AND kind='subscription'`, topicID).Scan(&enabled)
	if enabled {
		t.Fatal("restored schedule must be paused")
	}
}
