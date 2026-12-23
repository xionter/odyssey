package analysis

import (
	"math"
)

type HistoryResult struct {
	History       []Group `json:"history"`
	Changes       []int   `json:"change_indexes"`
	MinSegment    int     `json:"min_segment"`
	Penalty       float64 `json:"penalty"`
	Verdict       string  `json:"verdict"`
	BeforeTPS     float64 `json:"before_tps"`
	AfterTPS      float64 `json:"after_tps"`
	ChangePercent float64 `json:"change_percent"`
}

// CheckHistory determines the verdict using ED-PELT. History must be
// valid, compatible, chronological and strictly before Candidate. Indexes refer to history+candidate.
// A drop in a segment starting within Candidate also makes the report regression.
func CheckHistory(report *Report, history []Group) error {
	if report.Verdict != "regression" && report.Verdict != "no_regression" {
		return nil
	}
	result := &HistoryResult{History: history, Changes: []int{}, MinSegment: 3, Verdict: "insufficient_data"}
	report.EDPELT = result
	report.Algorithm = "ed_pelt"
	report.Verdict = "insufficient_data"
	report.Reason = "at least three history observations are required"
	if len(history) < result.MinSegment {
		return nil
	}
	all := append(append([]Group{}, history...), report.Candidate...)
	values := make([]float64, len(all))
	for i, group := range all {
		values[i] = group.TPS
	}
	result.Penalty = 3 * math.Log(float64(len(values)))
	changes, err := EDPELT(values, result.MinSegment, result.Penalty)
	if err != nil {
		return err
	}
	result.Changes = changes
	result.Verdict = "no_change_detected"
	report.Verdict = "no_regression"
	report.Reason = "ED-PELT detected no change"
	for i, boundary := range changes {
		if boundary < len(history) {
			continue
		}
		start, end := 0, len(values)
		if i > 0 {
			start = changes[i-1]
		}
		if i+1 < len(changes) {
			end = changes[i+1]
		}
		mean := func(values []float64) float64 {
			total := 0.0
			for i, value := range values {
				total += (value - total) / float64(i+1)
			}
			return total
		}
		result.BeforeTPS = mean(values[start:boundary])
		result.AfterTPS = mean(values[boundary:end])
		result.ChangePercent = 100 * (result.AfterTPS - result.BeforeTPS) / result.BeforeTPS
		result.Verdict = "change_detected"
		report.Reason = "ED-PELT detected a change without a TPS drop exceeding the threshold"
		if result.ChangePercent < -report.ThresholdPercent {
			result.Verdict = "regression"
			report.Verdict = "regression"
			report.Reason = "ED-PELT detected a TPS drop exceeding the configured threshold in the candidate"
			break
		}
	}
	return nil
}
