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
	ThresholdVerdict string         `json:"threshold_verdict,omitempty"`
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
	report := Report{Algorithm: "mean_tps_threshold", Baseline: baseline, Candidate: candidate, ThresholdPercent: thresholdPercent}
	if math.IsNaN(thresholdPercent) || math.IsInf(thresholdPercent, 0) || thresholdPercent <= 0 || thresholdPercent >= 100 {
		return report, fmt.Errorf("threshold percent must be finite and between 0 and 100 exclusive")
	}
	if len(baseline) == 0 || len(candidate) == 0 {
		return report, fmt.Errorf("baseline and candidate groups are required")
	}
	ids := make(map[uuid.UUID]bool)
	means := [2]float64{}
	for side, groups := range [][]Group{baseline, candidate} {
		for _, group := range groups {
			if ids[group.ID] {
				return report, fmt.Errorf("duplicate group ID: %s", group.ID)
			}
			ids[group.ID] = true
			switch {
			case !group.Valid:
				report.Reason = "group is marked invalid"
			case group.Profile == "" || group.Profile != baseline[0].Profile:
				report.Reason = "profiles must be nonempty and identical across all groups"
			case group.Commit == "" || group.Commit != groups[0].Commit:
				report.Reason = "commits must be nonempty and homogeneous within each side"
			case group.TPS <= 0 || math.IsNaN(group.TPS) || math.IsInf(group.TPS, 0):
				report.Reason = "TPS must be positive and finite"
			}
			if report.Reason != "" {
				report.Verdict = "invalid_experiment"
				return report, nil
			}
			means[side] += group.TPS / float64(len(groups))
		}
	}
	if len(baseline) < 3 || len(candidate) < 3 {
		report.Verdict = "insufficient_data"
		report.Reason = "at least three groups per side are required"
		return report, nil
	}
	report.BaselineTPS, report.CandidateTPS = means[0], means[1]
	report.ChangePercent = 100 * (report.CandidateTPS - report.BaselineTPS) / report.BaselineTPS
	if report.ChangePercent < -thresholdPercent {
		report.Verdict = "regression"
		report.Reason = "mean TPS drop exceeds the configured threshold"
	} else {
		report.Verdict = "no_regression"
		report.Reason = "mean TPS drop does not exceed the configured threshold"
	}
	return report, nil
}
