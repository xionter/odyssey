package analysis

import (
	"fmt"
	"math"

	"github.com/google/uuid"
)

type Group struct {
	ID        uuid.UUID `json:"id"`
	Commit    string    `json:"commit"`
	Profile   string    `json:"profile"`
	TPS       float64   `json:"tps"`
	LatencyMS float64   `json:"latency_ms"`
	Valid     bool      `json:"valid"`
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
