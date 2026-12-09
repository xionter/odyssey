ALTER TABLE benchmark_runs
    ADD COLUMN run_group_id UUID,
    ADD COLUMN agent_address TEXT;

CREATE INDEX IF NOT EXISTS benchmark_runs_group_idx ON benchmark_runs (run_group_id);
