ALTER TABLE benchmark_samples
    ADD COLUMN failed_transactions BIGINT NOT NULL DEFAULT 0 CHECK (failed_transactions >= 0);
