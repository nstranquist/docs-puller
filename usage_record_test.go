package main

import (
	"database/sql"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestRecordAIUsageSQLiteWAL(t *testing.T) {
	home := t.TempDir()
	t.Setenv("DOCS_PULLER_HOME", home)

	recordAIUsage("cohere", "rerank-3.5", "docs-puller.rerank_llm", 1000, 0, 0.2)

	dbPath := filepath.Join(home, "state", aiUsageDBFilename)
	info, err := os.Stat(dbPath)
	if err != nil {
		t.Fatalf("stat %s: %v", dbPath, err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("mode = %o, want 600", perm)
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()

	var journalMode string
	if err := db.QueryRow("PRAGMA journal_mode;").Scan(&journalMode); err != nil {
		t.Fatalf("pragma journal_mode: %v", err)
	}
	if journalMode != "wal" {
		t.Fatalf("journal_mode = %q, want wal", journalMode)
	}

	var provider, model, callSite string
	var inTok, outTok int
	var cents float64
	err = db.QueryRow(`SELECT provider, model, call_site, input_tokens, output_tokens, est_cents FROM ai_usage_events`).
		Scan(&provider, &model, &callSite, &inTok, &outTok, &cents)
	if err != nil {
		t.Fatalf("query row: %v", err)
	}
	if provider != "cohere" || model != "rerank-3.5" || callSite != "docs-puller.rerank_llm" || inTok != 1000 || outTok != 0 || cents != 0.2 {
		t.Fatalf("unexpected row: %q %q %q %d %d %v", provider, model, callSite, inTok, outTok, cents)
	}
}

func TestRecordAIUsageConcurrentWriters(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "state", aiUsageDBFilename)

	const workers = 6
	const perWorker = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers*perWorker)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				if err := recordAIUsageAt(dbPath, time.Now().UTC(), "tei", "bge-reranker", "test.concurrent", 4, 0, 0); err != nil {
					errs <- err
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent insert failed: %v", err)
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()

	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM ai_usage_events`).Scan(&count); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if count != workers*perWorker {
		t.Fatalf("count = %d, want %d", count, workers*perWorker)
	}
}
