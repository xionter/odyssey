package storage

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestSummaryMigrationPreservesLegacyData(t *testing.T) {
	databaseURL := os.Getenv("RESULTS_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("RESULTS_TEST_DATABASE_URL is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	admin, err := New(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schemaName := "summary_migration_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	quotedSchema := pgx.Identifier{schemaName}.Sanitize()
	if _, err := admin.pool.Exec(ctx, "CREATE SCHEMA "+quotedSchema); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanupCancel()
		if _, err := admin.pool.Exec(cleanupCtx, "DROP SCHEMA "+quotedSchema+" CASCADE"); err != nil {
			t.Errorf("drop isolated schema: %v", err)
		}
	}()
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.RuntimeParams["search_path"] = schemaName
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	repository := &PostgresRepository{pool: pool}
	legacyDDL, err := os.ReadFile("testdata/schema_before_summary.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(legacyDDL)); err != nil {
		t.Fatal(err)
	}
	runID, groupID := uuid.New(), uuid.New()
	started := time.Now().UTC().Truncate(time.Microsecond)
	if _, err := pool.Exec(ctx, `INSERT INTO benchmark_runs
	 (id, scenario, status, total_transactions, run_group_id, commit_hash, config, started_at)
	 VALUES ($1, 'pgbench', 'succeeded', 123, $2, 'legacy', '{"clients":2}', $3)`, runID, groupID, started); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO benchmark_samples
	 (run_id, interval_start, interval_seconds, num_transactions, failed_transactions,
	 latency_sum_us, latency_sum_sq_us2, tps, latency_avg_ms)
	 VALUES ($1, $2, 3, 120, 0, 120000, 120000000, 40, 1)`, runID, started); err != nil {
		t.Fatal(err)
	}
	var originalRun, originalSample string
	if err := pool.QueryRow(ctx, `SELECT to_jsonb(r)::text, to_jsonb(s)::text
	 FROM benchmark_runs r JOIN benchmark_samples s ON s.run_id = r.id
	 WHERE r.id = $1`, runID).Scan(&originalRun, &originalSample); err != nil {
		t.Fatal(err)
	}
	columns := []string{"summary_failed_transactions", "summary_duration_seconds", "summary_duration_source",
		"summary_tps", "summary_tps_definition", "summary_latency_avg_ms", "expected_generators"}
	if err := repository.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}

	var gotRun, gotSample string
	var summaryNull, legacyInvalid bool
	if err := pool.QueryRow(ctx, `SELECT (to_jsonb(r) - $2::text[])::text,
	 to_jsonb(s)::text, NOT g.valid AND g.total_transactions IS NULL
		 AND g.tps IS NULL AND g.latency_avg_ms IS NULL AND g.failed_transactions IS NULL,
	 r.summary_failed_transactions IS NULL AND r.summary_duration_seconds IS NULL
	 AND r.summary_duration_source IS NULL AND r.summary_tps IS NULL
	 AND r.summary_tps_definition IS NULL AND r.summary_latency_avg_ms IS NULL
			 AND r.expected_generators IS NULL
	 FROM benchmark_runs r JOIN benchmark_samples s ON s.run_id = r.id
	 JOIN benchmark_groups g ON g.run_group_id = r.run_group_id WHERE r.id = $1`, runID, columns).Scan(
		&gotRun, &gotSample, &legacyInvalid, &summaryNull); err != nil {
		t.Fatal(err)
	}
	if gotRun != originalRun || gotSample != originalSample || !legacyInvalid || !summaryNull {
		t.Fatalf("migration changed legacy data: run=%s sample=%s legacyInvalid=%v summaryNull=%v", gotRun, gotSample, legacyInvalid, summaryNull)
	}
}
