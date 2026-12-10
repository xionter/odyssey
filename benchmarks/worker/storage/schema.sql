CREATE TABLE IF NOT EXISTS benchmark_runs (
    id UUID PRIMARY KEY,
    commit_hash TEXT,
    scenario TEXT NOT NULL,
    status TEXT NOT NULL,
    pgbench_version TEXT,
    pgbench_args JSONB NOT NULL DEFAULT '{}'::jsonb,
    config JSONB NOT NULL DEFAULT '{}'::jsonb,
    environment JSONB,
    started_at TIMESTAMPTZ,
    finished_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    error_message TEXT,
    total_transactions BIGINT,
    environment_id TEXT,
    odyssey_config TEXT,
    odyssey_config_sha256 TEXT,
    postgres_config TEXT,
    postgres_config_sha256 TEXT,
    run_group_id UUID,
    agent_address TEXT
);

ALTER TABLE benchmark_runs
    ADD COLUMN IF NOT EXISTS config JSONB NOT NULL DEFAULT '{}'::jsonb,
    ADD COLUMN IF NOT EXISTS environment JSONB,
    ADD COLUMN IF NOT EXISTS total_transactions BIGINT,
    ADD COLUMN IF NOT EXISTS environment_id TEXT,
    ADD COLUMN IF NOT EXISTS odyssey_config TEXT,
    ADD COLUMN IF NOT EXISTS odyssey_config_sha256 TEXT,
    ADD COLUMN IF NOT EXISTS postgres_config TEXT,
    ADD COLUMN IF NOT EXISTS postgres_config_sha256 TEXT,
    ADD COLUMN IF NOT EXISTS run_group_id UUID,
    ADD COLUMN IF NOT EXISTS agent_address TEXT;

ALTER TABLE benchmark_runs DROP CONSTRAINT IF EXISTS benchmark_runs_status_check;
ALTER TABLE benchmark_runs
    ADD CONSTRAINT benchmark_runs_status_check
    CHECK (status IN ('queued', 'running', 'collecting', 'uploading', 'succeeded', 'failed', 'cancelled'));

ALTER TABLE benchmark_runs DROP CONSTRAINT IF EXISTS benchmark_runs_total_transactions_check;
ALTER TABLE benchmark_runs
    ADD CONSTRAINT benchmark_runs_total_transactions_check CHECK (total_transactions >= 0);

CREATE INDEX IF NOT EXISTS benchmark_runs_group_idx ON benchmark_runs (run_group_id);

CREATE TABLE IF NOT EXISTS benchmark_samples (
    run_id UUID NOT NULL REFERENCES benchmark_runs(id) ON DELETE CASCADE,
    interval_start TIMESTAMPTZ NOT NULL,
    interval_seconds DOUBLE PRECISION NOT NULL CHECK (interval_seconds > 0),
    num_transactions BIGINT NOT NULL CHECK (num_transactions >= 0),
    failed_transactions BIGINT NOT NULL DEFAULT 0,
    latency_sum_us BIGINT NOT NULL CHECK (latency_sum_us >= 0),
    latency_sum_sq_us2 BIGINT NOT NULL CHECK (latency_sum_sq_us2 >= 0),
    latency_min_us BIGINT CHECK (latency_min_us >= 0),
    latency_max_us BIGINT CHECK (latency_max_us >= 0),
    tps DOUBLE PRECISION NOT NULL CHECK (tps >= 0),
    latency_avg_ms DOUBLE PRECISION,
    latency_stddev_ms DOUBLE PRECISION,
    PRIMARY KEY (run_id, interval_start)
);

ALTER TABLE benchmark_samples
    ADD COLUMN IF NOT EXISTS failed_transactions BIGINT NOT NULL DEFAULT 0;

ALTER TABLE benchmark_samples DROP CONSTRAINT IF EXISTS benchmark_samples_failed_transactions_check;
ALTER TABLE benchmark_samples
    ADD CONSTRAINT benchmark_samples_failed_transactions_check CHECK (failed_transactions >= 0);
