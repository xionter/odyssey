ALTER TABLE benchmark_runs
    ADD COLUMN total_transactions BIGINT CHECK (total_transactions >= 0),
    ADD COLUMN environment_id TEXT,
    ADD COLUMN odyssey_config TEXT,
    ADD COLUMN odyssey_config_sha256 TEXT,
    ADD COLUMN postgres_config TEXT,
    ADD COLUMN postgres_config_sha256 TEXT;
