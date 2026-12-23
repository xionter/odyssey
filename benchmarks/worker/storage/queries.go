package storage

const (
	createRunQuery = `
		INSERT INTO benchmark_runs
			(id, commit_hash, scenario, status, endpoint, pgbench_version, pgbench_args, config, stand, started_at, finished_at, created_at, error_message,
	             stand_id, odyssey_config, odyssey_config_sha256, postgres_config, postgres_config_sha256,
	             run_group_id, agent_address, expected_generators)
			VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, $8::jsonb, $9::jsonb, $10, $11, COALESCE($12::timestamptz, NOW()), $13, $14, $15, $16, $17, $18, $19, $20, NULLIF($21, 0))
			ON CONFLICT (id) DO NOTHING
	`

	benchmarkRunExistsQuery = `
		SELECT EXISTS (
			SELECT 1
			FROM benchmark_runs
			WHERE id = $1
		)
	`

	deleteSamplesQuery = `
		DELETE FROM benchmark_samples
		WHERE run_id = $1
	`

	updateRunStatusQuery = `
		UPDATE benchmark_runs
		SET status = $2,
			finished_at = $3,
			error_message = $4
		WHERE id = $1
	`

	saveResultQuery = `
		UPDATE benchmark_runs
		SET pgbench_version = $2,
			started_at = COALESCE($3::timestamptz, started_at),
			finished_at = $4,
			total_transactions = $5,
			summary_failed_transactions = $6,
			summary_duration_seconds = $7,
			summary_duration_source = NULLIF($8, ''),
			summary_tps = $9,
			summary_tps_definition = NULLIF($10, ''),
			summary_latency_avg_ms = $11,
			status = $12,
			error_message = $13
		WHERE id = $1
	`

	saveRunSummaryQuery = `
		UPDATE benchmark_runs
		SET total_transactions = $2,
			summary_failed_transactions = $3,
			summary_duration_seconds = $4,
			summary_duration_source = NULLIF($5, ''),
			summary_tps = $6,
			summary_tps_definition = NULLIF($7, ''),
			summary_latency_avg_ms = $8
		WHERE id = $1
	`

	updateRunMetadataQuery = `
		UPDATE benchmark_runs
		SET pgbench_version = $2
		WHERE id = $1
	`
)

var benchmarkSampleColumns = []string{
	"run_id",
	"interval_start",
	"interval_seconds",
	"num_transactions",
	"latency_sum_us",
	"latency_sum_sq_us2",
	"latency_min_us",
	"latency_max_us",
	"tps",
	"latency_avg_ms",
	"latency_stddev_ms",
	"failed_transactions",
}
