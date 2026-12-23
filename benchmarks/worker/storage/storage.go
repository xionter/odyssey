package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/yandex/odyssey/benchmarks/worker/models"
)

var ErrRunNotFound = errors.New("benchmark run not found")

type Repository interface {
	CreateRun(ctx context.Context, run models.BenchmarkRun) error
	SaveSamples(ctx context.Context, runID uuid.UUID, samples []models.BenchmarkSample) error
	SetStatus(ctx context.Context, runID uuid.UUID, status string, finishedAt *time.Time, message *string) error
	SetPgbenchVersion(ctx context.Context, runID uuid.UUID, version string) error
	CompleteRun(ctx context.Context, runID uuid.UUID, finishedAt time.Time) error
	FailRun(ctx context.Context, runID uuid.UUID, finishedAt time.Time, message string) error
}

type PostgresRepository struct {
	pool *pgxpool.Pool
}

func New(ctx context.Context, databaseURL string) (*PostgresRepository, error) {
	if databaseURL == "" {
		return nil, fmt.Errorf("database URL is empty")
	}
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("parse results database URL: %w", err)
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("create results database pool: %w", err)
	}
	repository := &PostgresRepository{pool: pool}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping results database: %w", err)
	}
	return repository, nil
}

func NewFromEnv(ctx context.Context) (*PostgresRepository, error) {
	return New(ctx, os.Getenv("RESULTS_DATABASE_URL"))
}

func (r *PostgresRepository) Close() {
	if r != nil && r.pool != nil {
		r.pool.Close()
	}
}

func (r *PostgresRepository) CreateRun(ctx context.Context, run models.BenchmarkRun) error {
	return createRun(ctx, r.pool, run)
}

func createRun(ctx context.Context, db interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, run models.BenchmarkRun) error {
	args := run.PgbenchArgs
	if args == nil {
		args = map[string]any{}
	}
	argsJSON, err := json.Marshal(args)
	if err != nil {
		return fmt.Errorf("marshal pgbench arguments: %w", err)
	}
	config := run.Config
	if config == nil {
		config = args
	}
	configJSON, err := json.Marshal(config)
	if err != nil {
		return fmt.Errorf("marshal benchmark config: %w", err)
	}
	standJSON, err := json.Marshal(run.Stand)
	if err != nil {
		return fmt.Errorf("marshal benchmark stand: %w", err)
	}
	endpoint := run.Endpoint
	if endpoint == "" {
		endpoint = "odyssey"
	}
	var createdAt any
	if !run.CreatedAt.IsZero() {
		createdAt = run.CreatedAt
	}
	_, err = db.Exec(ctx, createRunQuery,
		run.ID, run.CommitHash, run.Scenario, run.Status, endpoint, run.PgbenchVersion,
		argsJSON, configJSON, standJSON, run.StartedAt, run.FinishedAt,
		createdAt, run.ErrorMessage, run.StandID, run.OdysseyConfig,
		run.OdysseyConfigHash, run.PostgresConfig, run.PostgresConfigHash,
		run.RunGroupID, run.AgentAddress, run.ExpectedGenerators,
	)
	if err != nil {
		return fmt.Errorf("create benchmark run %s: %w", run.ID, err)
	}
	return nil
}

func (r *PostgresRepository) CreateRuns(ctx context.Context, run models.BenchmarkRun, agents []string) ([]uuid.UUID, error) {
	if len(agents) == 0 {
		return nil, fmt.Errorf("expected agents are empty")
	}
	seen := make(map[string]bool, len(agents))
	for _, agent := range agents {
		if strings.TrimSpace(agent) == "" || seen[agent] {
			return nil, fmt.Errorf("empty or duplicate agent address %q", agent)
		}
		seen[agent] = true
	}
	if run.RunGroupID == uuid.Nil {
		run.RunGroupID = uuid.New()
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin create runs transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	run.ExpectedGenerators = len(agents)
	ids := make([]uuid.UUID, len(agents))
	for i, agent := range agents {
		run.ID = uuid.New()
		run.AgentAddress = agent
		if err := createRun(ctx, tx, run); err != nil {
			return nil, err
		}
		ids[i] = run.ID
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit benchmark group %s: %w", run.RunGroupID, err)
	}
	return ids, nil
}

func (r *PostgresRepository) SaveResult(ctx context.Context, runID uuid.UUID, result models.BenchmarkRunResult) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin save result transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	status := "succeeded"
	if result.ErrorMessage != nil {
		status = "failed"
	}
	summary := result.Summary
	tag, err := tx.Exec(ctx, saveResultQuery, runID, result.Version, result.StartedAt,
		result.FinishedAt, result.TotalTransactions, summary.FailedTransactions,
		summary.DurationSeconds, summary.DurationSource, summary.TPS, summary.TPSDefinition,
		summary.LatencyAvgMS, status, result.ErrorMessage)
	if err != nil {
		return fmt.Errorf("save benchmark result %s: %w", runID, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("%w: %s", ErrRunNotFound, runID)
	}
	if err := saveSamples(ctx, tx, runID, result.Samples); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit benchmark result %s: %w", runID, err)
	}
	return nil
}

func (r *PostgresRepository) SaveSamples(ctx context.Context, runID uuid.UUID, samples []models.BenchmarkSample) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin save samples transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	var exists bool
	if err := tx.QueryRow(ctx, benchmarkRunExistsQuery, runID).Scan(&exists); err != nil {
		return fmt.Errorf("check benchmark run %s: %w", runID, err)
	}
	if !exists {
		return fmt.Errorf("%w: %s", ErrRunNotFound, runID)
	}
	if err := saveSamples(ctx, tx, runID, samples); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit samples for run %s: %w", runID, err)
	}
	return nil
}

func saveSamples(ctx context.Context, tx pgx.Tx, runID uuid.UUID, samples []models.BenchmarkSample) error {
	if _, err := tx.Exec(ctx, deleteSamplesQuery, runID); err != nil {
		return fmt.Errorf("delete existing samples for run %s: %w", runID, err)
	}

	rows := make([][]any, len(samples))
	for i, sample := range samples {
		rows[i] = []any{
			runID, sample.IntervalStart, sample.IntervalSeconds, sample.NumTransactions,
			sample.LatencySumUS, sample.LatencySumSqUS, sample.LatencyMinUS, sample.LatencyMaxUS,
			sample.TPS, sample.LatencyAvgMS, sample.LatencyStddevMS, sample.FailedTransactions,
		}
	}
	_, err := tx.CopyFrom(
		ctx,
		pgx.Identifier{"benchmark_samples"},
		benchmarkSampleColumns,
		pgx.CopyFromRows(rows),
	)
	if err != nil {
		return fmt.Errorf("save samples for run %s: %w", runID, err)
	}
	return nil
}

func (r *PostgresRepository) SaveRunInfo(ctx context.Context, runID uuid.UUID, version string, startedAt time.Time, transactions *int64) error {
	result, err := r.pool.Exec(ctx, `UPDATE benchmark_runs SET pgbench_version = $2, started_at = $3, total_transactions = $4 WHERE id = $1`, runID, version, startedAt, transactions)
	if err != nil {
		return fmt.Errorf("save run info %s: %w", runID, err)
	}
	if result.RowsAffected() != 1 {
		return fmt.Errorf("%w: %s", ErrRunNotFound, runID)
	}
	return nil
}

func (r *PostgresRepository) SaveRunSummary(ctx context.Context, runID uuid.UUID, transactions *int64, summary models.PgbenchSummary) error {
	result, err := r.pool.Exec(ctx, saveRunSummaryQuery, runID, transactions,
		summary.FailedTransactions, summary.DurationSeconds, summary.DurationSource,
		summary.TPS, summary.TPSDefinition, summary.LatencyAvgMS)
	if err != nil {
		return fmt.Errorf("save run summary %s: %w", runID, err)
	}
	if result.RowsAffected() != 1 {
		return fmt.Errorf("%w: %s", ErrRunNotFound, runID)
	}
	return nil
}

func (r *PostgresRepository) CompleteRun(ctx context.Context, runID uuid.UUID, finishedAt time.Time) error {
	return r.SetStatus(ctx, runID, "succeeded", &finishedAt, nil)
}

func (r *PostgresRepository) FailRun(ctx context.Context, runID uuid.UUID, finishedAt time.Time, message string) error {
	return r.SetStatus(ctx, runID, "failed", &finishedAt, &message)
}

func (r *PostgresRepository) SetStatus(ctx context.Context, runID uuid.UUID, status string, finishedAt *time.Time, message *string) error {
	result, err := r.pool.Exec(ctx, updateRunStatusQuery, runID, status, finishedAt, message)
	if err != nil {
		return fmt.Errorf("update benchmark run %s status: %w", runID, err)
	}
	if result.RowsAffected() != 1 {
		return fmt.Errorf("%w: %s", ErrRunNotFound, runID)
	}
	return nil
}

func (r *PostgresRepository) SetPgbenchVersion(ctx context.Context, runID uuid.UUID, version string) error {
	result, err := r.pool.Exec(ctx, updateRunMetadataQuery, runID, version)
	if err != nil {
		return fmt.Errorf("update benchmark run %s pgbench version: %w", runID, err)
	}
	if result.RowsAffected() != 1 {
		return fmt.Errorf("%w: %s", ErrRunNotFound, runID)
	}
	return nil
}
