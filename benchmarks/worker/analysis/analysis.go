package analysis

import (
	"fmt"
	"math"

	"github.com/google/uuid"
)

type Group struct {
	ID              uuid.UUID `json:"id"`
	Commit          string    `json:"commit"`
	Profile         string    `json:"profile"`
	WorkloadProfile string    `json:"workload_profile,omitempty"`
	Endpoint        string    `json:"endpoint,omitempty"`
	TPS             float64   `json:"tps"`
	LatencyMS       float64   `json:"latency_ms"`
	Valid           bool      `json:"valid"`
}

type OverheadReport struct {
	Algorithm          string  `json:"algorithm"`
	Baseline           []Group `json:"baseline"`
	Candidate          []Group `json:"candidate"`
	BaselineTPS        float64 `json:"baseline_tps"`
	CandidateTPS       float64 `json:"candidate_tps"`
	TPSRatio           float64 `json:"tps_ratio"`
	TPSLossPercent     float64 `json:"tps_loss_percent"`
	BaselineLatencyMS  float64 `json:"baseline_latency_ms"`
	CandidateLatencyMS float64 `json:"candidate_latency_ms"`
	LatencyRatio       float64 `json:"latency_ratio"`
}

func CompareDirect(baseline, candidate []Group) (OverheadReport, error) {
	report := OverheadReport{
		Algorithm: "direct_pg_overhead",
		Baseline:  baseline,
		Candidate: candidate,
	}
	if err := validateDirectGroups(baseline, candidate); err != nil {
		return report, err
	}
	report.BaselineTPS = meanTPS(baseline)
	report.CandidateTPS = meanTPS(candidate)
	report.BaselineLatencyMS = meanLatency(baseline)
	report.CandidateLatencyMS = meanLatency(candidate)
	if report.BaselineTPS <= 0 || report.BaselineLatencyMS <= 0 {
		return report, fmt.Errorf("baseline metrics must be positive")
	}
	report.TPSRatio = report.CandidateTPS / report.BaselineTPS
	report.TPSLossPercent = 100 * (1 - report.TPSRatio)
	report.LatencyRatio = report.CandidateLatencyMS / report.BaselineLatencyMS
	return report, nil
}

func validateDirectGroups(baseline, candidate []Group) error {
	if len(baseline) == 0 || len(candidate) == 0 {
		return fmt.Errorf("both direct PostgreSQL and Odyssey groups are required")
	}
	workload := ""
	commit := ""
	validate := func(groups []Group, endpoint string) error {
		for _, group := range groups {
			if !group.Valid || group.TPS <= 0 || group.LatencyMS <= 0 || group.Commit == "" || group.WorkloadProfile == "" {
				return fmt.Errorf("invalid group %s", group.ID)
			}
			if group.Endpoint != endpoint {
				return fmt.Errorf("group %s has endpoint %q, want %q", group.ID, group.Endpoint, endpoint)
			}
			if workload == "" {
				workload = group.WorkloadProfile
			} else if group.WorkloadProfile != workload {
				return fmt.Errorf("groups have incompatible workloads")
			}
			if commit == "" {
				commit = group.Commit
			} else if group.Commit != commit {
				return fmt.Errorf("groups have incompatible commits")
			}
		}
		return nil
	}
	if err := validate(baseline, "direct-pg"); err != nil {
		return err
	}
	return validate(candidate, "odyssey")
}

type Report struct {
	EDPELT           *HistoryResult `json:"ed_pelt,omitempty"`
	Algorithm        string         `json:"algorithm"`
	Baseline         []Group        `json:"baseline"`
	Candidate        []Group        `json:"candidate"`
	ThresholdPercent float64        `json:"threshold_percent"`
	Verdict          string         `json:"verdict"`
	Reason           string         `json:"reason"`
	BaselineTPS      float64        `json:"baseline_tps"`
	CandidateTPS     float64        `json:"candidate_tps"`
	ChangePercent    float64        `json:"change_percent"`
}

func Compare(baseline, candidate []Group, thresholdPercent float64) (Report, error) {
	report := Report{Algorithm: "ed_pelt", Baseline: baseline, Candidate: candidate, ThresholdPercent: thresholdPercent}
	if thresholdPercent <= 0 || thresholdPercent >= 100 || math.IsNaN(thresholdPercent) || math.IsInf(thresholdPercent, 0) {
		return report, fmt.Errorf("threshold percent must be between 0 and 100")
	}
	if len(baseline) < 3 || len(candidate) < 3 {
		report.Verdict, report.Reason = "insufficient_data", "at least three groups per side are required"
		return report, nil
	}
	if err := validateGroups(append(append([]Group{}, baseline...), candidate...)); err != nil {
		report.Verdict, report.Reason = "invalid_experiment", err.Error()
		return report, nil
	}
	report.BaselineTPS = meanTPS(baseline)
	report.CandidateTPS = meanTPS(candidate)
	report.ChangePercent = 100 * (report.CandidateTPS - report.BaselineTPS) / report.BaselineTPS
	report.Verdict, report.Reason = "no_regression", "ED-PELT detected no change"
	return report, CheckHistory(&report, baseline)
}

func meanTPS(groups []Group) float64 {
	total := 0.0
	for _, group := range groups {
		total += group.TPS
	}
	return total / float64(len(groups))
}

func meanLatency(groups []Group) float64 {
	total := 0.0
	for _, group := range groups {
		total += group.LatencyMS
	}
	return total / float64(len(groups))
}

func validateGroups(groups []Group) error {
	profile := groups[0].Profile
	seen := make(map[uuid.UUID]bool, len(groups))
	for _, group := range groups {
		if seen[group.ID] {
			return fmt.Errorf("duplicate group ID: %s", group.ID)
		}
		seen[group.ID] = true
		if !group.Valid || group.Profile == "" || group.Profile != profile || group.Commit == "" || group.TPS <= 0 || math.IsNaN(group.TPS) || math.IsInf(group.TPS, 0) {
			return fmt.Errorf("invalid or incompatible group %s", group.ID)
		}
	}
	return nil
}
