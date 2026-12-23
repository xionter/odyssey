package models

import (
	"time"

	"github.com/google/uuid"
)

type BenchmarkRun struct {
	Endpoint           string
	StandID            string
	OdysseyConfig      string
	OdysseyConfigHash  string
	PostgresConfig     string
	PostgresConfigHash string
	ID                 uuid.UUID
	RunGroupID         uuid.UUID
	AgentAddress       string
	ExpectedGenerators int
	CommitHash         *string
	Scenario           string
	Status             string
	PgbenchVersion     *string
	PgbenchArgs        map[string]any
	Config             map[string]any
	Stand              map[string]any
	StartedAt          *time.Time
	FinishedAt         *time.Time
	CreatedAt          time.Time
	ErrorMessage       *string
}

type BenchmarkRunResult struct {
	Version           string
	StartedAt         *time.Time
	FinishedAt        time.Time
	TotalTransactions *int64
	Summary           PgbenchSummary
	Samples           []BenchmarkSample
	ErrorMessage      *string
}

type PgbenchSummary struct {
	FailedTransactions *int64
	DurationSeconds    *float64
	DurationSource     string
	TPS                *float64
	TPSDefinition      string
	LatencyAvgMS       *float64
}

type BenchmarkSample struct {
	IntervalStart time.Time

	IntervalSeconds    float64
	NumTransactions    int64
	FailedTransactions int64

	LatencySumUS   int64
	LatencySumSqUS int64
	LatencyMinUS   *int64
	LatencyMaxUS   *int64

	TPS             float64
	LatencyAvgMS    *float64
	LatencyStddevMS *float64
}
