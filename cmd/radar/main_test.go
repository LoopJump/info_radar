package main

import (
	"database/sql"
	"os"
	"sync"
	"testing"
)

// Use a dedicated disposable database; this test exercises real PostgreSQL locks.
func TestMigrateConcurrentAndRepeat(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var wg sync.WaitGroup
	errors := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); errors <- migrate(db) }()
	}
	wg.Wait()
	close(errors)
	for err := range errors {
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := migrate(db); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM schema_migrations WHERE version=1`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("migration records = %d, want 1", count)
	}
	var table string
	if err := db.QueryRow(`SELECT 'reading_state'::regclass::text`).Scan(&table); err != nil {
		t.Fatal(err)
	}
}
