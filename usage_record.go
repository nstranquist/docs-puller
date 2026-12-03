package main

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nstranquist/docs-puller/internal/apppaths"
	_ "modernc.org/sqlite"
)

const aiUsageDBFilename = "ai-usage.sqlite"

const aiUsageSchema = `
CREATE TABLE IF NOT EXISTS ai_usage_events (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	ts TEXT NOT NULL,
	provider TEXT NOT NULL,
	model TEXT NOT NULL,
	call_site TEXT NOT NULL,
	input_tokens INTEGER NOT NULL,
	output_tokens INTEGER NOT NULL,
	est_cents REAL NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_ai_usage_events_ts ON ai_usage_events(ts);
`

// recordAIUsage appends one event to the docs-puller SQLite WAL usage log
// (~/.docs-puller/state/ai-usage.sqlite by default; the legacy state dir
// applies under DOCS_PULLER_LEGACY_NDEV_PATHS=1 — see internal/apppaths).
//
// Best-effort: failures (missing HOME, read-only FS, SQLite errors)
// are swallowed so the calling AI path never blocks on auditing.
//
// Pass estCents as 0 when the caller doesn't have pricing handy — the
// audit retains token counts; only the dollar figure is partial. Pass
// a non-zero fractional cents value when the caller already computed
// cost (e.g. rerank_llm has its own pricing table that pre-dates the
// central registry). EstCents is fractional USD cents (float64) so
// sub-cent calls don't collapse to zero in per-event rounding.
func recordAIUsage(provider, model, callSite string, inputTokens, outputTokens int, estCents float64) {
	dir, err := apppaths.UsageLogDir()
	if err != nil {
		return
	}
	_ = recordAIUsageAt(filepath.Join(dir, aiUsageDBFilename), time.Now().UTC(), provider, model, callSite, inputTokens, outputTokens, estCents)
}

func openAIUsageDB(dbPath string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(NORMAL)")
	dsn := "file:" + filepath.ToSlash(dbPath) + "?" + q.Encode()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := retrySQLiteBusy(func() error {
		_, execErr := db.Exec(aiUsageSchema)
		return execErr
	}); err != nil {
		_ = db.Close()
		return nil, err
	}
	_ = os.Chmod(dbPath, 0o600)
	return db, nil
}

func recordAIUsageAt(dbPath string, ts time.Time, provider, model, callSite string, inputTokens, outputTokens int, estCents float64) error {
	usageRecordMu.Lock()
	defer usageRecordMu.Unlock()

	db, err := openAIUsageDB(dbPath)
	if err != nil {
		return err
	}
	defer db.Close()

	tsStr := ts.UTC().Format(time.RFC3339Nano)
	return retrySQLiteBusy(func() error {
		_, execErr := db.Exec(
			`INSERT INTO ai_usage_events (ts, provider, model, call_site, input_tokens, output_tokens, est_cents) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			tsStr, provider, model, callSite, inputTokens, outputTokens, estCents,
		)
		return execErr
	})
}

func retrySQLiteBusy(fn func() error) error {
	var err error
	backoff := 10 * time.Millisecond
	for attempt := 0; attempt < 8; attempt++ {
		err = fn()
		if err == nil {
			return nil
		}
		msg := err.Error()
		if !strings.Contains(msg, "SQLITE_BUSY") && !strings.Contains(msg, "database is locked") {
			return err
		}
		time.Sleep(backoff)
		if backoff < 150*time.Millisecond {
			backoff *= 2
		}
	}
	return fmt.Errorf("sqlite busy retries exhausted: %w", err)
}

// usageRecordMu serializes inserts from concurrent goroutines in the
// same docs-puller invocation. Cross-process safety is handled by
// SQLite WAL mode with busy_timeout and bounded retry.
var usageRecordMu sync.Mutex
