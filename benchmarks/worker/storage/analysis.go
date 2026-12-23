package storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/google/uuid"
	"github.com/yandex/odyssey/benchmarks/worker/analysis"
)

func (r *PostgresRepository) LoadAnalysisGroups(ctx context.Context, ids []uuid.UUID) ([]analysis.Group, error) {
	groups := make([]analysis.Group, 0, len(ids))
	for _, id := range ids {
		group, err := r.loadAnalysisGroup(ctx, id)
		if err != nil {
			return nil, err
		}
		groups = append(groups, group)
	}
	return groups, nil
}

func (r *PostgresRepository) loadAnalysisGroup(ctx context.Context, id uuid.UUID) (analysis.Group, error) {
	group := analysis.Group{ID: id, Valid: true}
	rows, err := r.pool.Query(ctx, `SELECT g.valid, g.tps, g.latency_avg_ms,
		coalesce(r.commit_hash, ''), coalesce(r.stand_id, ''),
		coalesce(r.endpoint, ''),
		coalesce(r.odyssey_config_sha256, ''), coalesce(r.postgres_config_sha256, ''),
		coalesce(r.pgbench_version, ''), r.scenario, r.pgbench_args,
		r.expected_generators, coalesce(r.agent_address, ''),
		r.summary_duration_seconds, coalesce(r.summary_duration_source, ''),
		coalesce(r.summary_tps_definition, '')
		FROM benchmark_groups g JOIN benchmark_runs r USING (run_group_id)
		WHERE g.run_group_id = $1`, id)
	if err != nil {
		return group, fmt.Errorf("load analysis group %s: %w", id, err)
	}
	defer rows.Close()
	var firstProfile []byte
	var agents []string
	var expectedCount int
	for rows.Next() {
		var valid bool
		var tps, latency, duration *float64
		var commit, stand, endpoint, odysseyHash, postgresHash, version, scenario, agent, source, definition string
		var argsJSON []byte
		var expected *int
		if err := rows.Scan(&valid, &tps, &latency, &commit, &stand, &endpoint,
			&odysseyHash, &postgresHash, &version, &scenario, &argsJSON,
			&expected, &agent, &duration, &source, &definition); err != nil {
			return group, fmt.Errorf("scan analysis group %s: %w", id, err)
		}
		if !valid || tps == nil || latency == nil {
			group.Valid = false
		}
		if tps != nil {
			group.TPS = *tps
		}
		if latency != nil {
			group.LatencyMS = *latency
		}
		if len(agents) == 0 {
			group.Endpoint = endpoint
		}
		for _, value := range []string{commit, stand, endpoint, odysseyHash, postgresHash, version, scenario, agent, source, definition} {
			if strings.TrimSpace(value) == "" {
				group.Valid = false
			}
		}
		if scenario != "pgbench" {
			group.Valid = false
		}
		var args map[string]any
		decoder := json.NewDecoder(bytes.NewReader(argsJSON))
		decoder.UseNumber()
		if err := decoder.Decode(&args); err != nil || len(args) == 0 {
			group.Valid = false
		}
		requested, argsValid := analysisArgs(args)
		if !argsValid {
			group.Valid = false
		}
		if duration == nil || !positiveFinite(*duration) {
			group.Valid = false
		} else {
			switch source {
			case "requested":
				if *duration != requested {
					group.Valid = false
				}
			case "actual":
				if math.Abs(*duration-requested) > math.Max(1, requested*0.1) {
					group.Valid = false
				}
			default:
				group.Valid = false
			}
		}
		if expected == nil || *expected <= 0 {
			group.Valid = false
		}
		// Only stored configuration snapshots are compared, not live configuration.
		profile, err := json.Marshal(map[string]any{
			"stand": stand, "endpoint": endpoint, "odyssey_config_sha256": odysseyHash,
			"postgres_config_sha256": postgresHash, "pgbench_version": version,
			"scenario": scenario, "pgbench_args": args, "expected_generators": expected,
			"duration_source": source, "duration_seconds": requested, "tps_definition": definition,
		})
		if err != nil {
			return group, fmt.Errorf("encode analysis profile %s: %w", id, err)
		}
		if len(agents) == 0 {
			group.Commit = commit
			firstProfile = profile
			if expected != nil {
				expectedCount = *expected
			}
		} else if commit != group.Commit || !bytes.Equal(profile, firstProfile) {
			group.Valid = false
		}
		workloadArgs := make(map[string]any, len(args))
		for key, value := range args {
			if key != "host" && key != "port" && key != "endpoint" {
				workloadArgs[key] = value
			}
		}
		workloadProfile, err := json.Marshal(map[string]any{
			"stand": stand, "postgres_config_sha256": postgresHash, "pgbench_version": version,
			"scenario": scenario, "pgbench_args": workloadArgs, "expected_generators": expected,
			"duration_source": source, "duration_seconds": requested, "tps_definition": definition,
		})
		if err != nil {
			return group, fmt.Errorf("encode workload profile %s: %w", id, err)
		}
		workloadHash := fmt.Sprintf("%x", sha256.Sum256(workloadProfile))
		if group.WorkloadProfile == "" {
			group.WorkloadProfile = workloadHash
		} else if group.WorkloadProfile != workloadHash {
			group.Valid = false
		}
		agents = append(agents, agent)
	}
	if err := rows.Err(); err != nil {
		return group, fmt.Errorf("read analysis group %s: %w", id, err)
	}
	if len(agents) == 0 {
		return group, fmt.Errorf("analysis group %s not found", id)
	}
	sort.Strings(agents)
	if len(agents) != expectedCount || !positiveFinite(group.TPS) || !positiveFinite(group.LatencyMS) {
		group.Valid = false
	}
	for i := 1; i < len(agents); i++ {
		if agents[i] == agents[i-1] {
			group.Valid = false
		}
	}
	profile, err := json.Marshal(struct {
		Metadata json.RawMessage `json:"metadata"`
		Agents   []string        `json:"agents"`
	}{firstProfile, agents})
	if err != nil {
		return group, fmt.Errorf("encode analysis group profile %s: %w", id, err)
	}
	group.Profile = fmt.Sprintf("%x", sha256.Sum256(profile))
	return group, nil
}

func analysisArgs(args map[string]any) (float64, bool) {
	integer := func(key string, min, max float64) (float64, bool) {
		number, ok := args[key].(json.Number)
		if !ok {
			return 0, false
		}
		value, err := number.Float64()
		return value, err == nil && !math.IsNaN(value) && !math.IsInf(value, 0) &&
			math.Trunc(value) == value && value >= min && value <= max
	}
	duration, durationOK := integer("duration", 1, 86400)
	if !durationOK {
		duration = 0
	}
	_, clientsOK := integer("clients", 1, 10000)
	_, progressOK := integer("progress", 1, duration)
	_, portOK := integer("port", 1, 65535)
	_, warmupOK := integer("warmup_seconds", 0, math.MaxFloat64)
	for _, key := range []string{"host", "db", "user"} {
		value, ok := args[key].(string)
		if !ok || strings.TrimSpace(value) == "" {
			return duration, false
		}
	}
	return duration, durationOK && clientsOK && progressOK && portOK && warmupOK &&
		args["protocol"] == "simple" && args["workload"] == "tpcb-like"
}

func positiveFinite(value float64) bool {
	return value > 0 && !math.IsNaN(value) && !math.IsInf(value, 0)
}

func (r *PostgresRepository) SaveComparison(ctx context.Context, report analysis.Report) (uuid.UUID, error) {
	return r.saveComparison(ctx, report)
}

func (r *PostgresRepository) SaveOverheadComparison(ctx context.Context, report analysis.OverheadReport) (uuid.UUID, error) {
	return r.saveComparison(ctx, report)
}

func (r *PostgresRepository) saveComparison(ctx context.Context, report any) (uuid.UUID, error) {
	data, err := json.Marshal(report)
	if err != nil {
		return uuid.Nil, fmt.Errorf("encode comparison report: %w", err)
	}
	id := uuid.New()
	if _, err := r.pool.Exec(ctx, `INSERT INTO benchmark_comparisons (id, report) VALUES ($1, $2)`, id, data); err != nil {
		return uuid.Nil, fmt.Errorf("save comparison %s: %w", id, err)
	}
	return id, nil
}
