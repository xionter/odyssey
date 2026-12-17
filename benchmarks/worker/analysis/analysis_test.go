package analysis

import (
	"math"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func groups(commit string, values ...float64) []Group {
	result := make([]Group, len(values))
	for i, value := range values {
		result[i] = Group{ID: uuid.New(), Commit: commit, Profile: "profile", TPS: value, Valid: true}
	}
	return result
}

func TestCompareEDPELT(t *testing.T) {
	baseline := groups("base", 100, 100, 100)
	candidate := groups("candidate", 60, 60, 60)
	report, err := Compare(baseline, candidate, 10)
	if err != nil {
		t.Fatal(err)
	}
	if report.BaselineTPS != 100 || report.CandidateTPS != 60 || report.ChangePercent != -40 || report.Verdict != "regression" {
		t.Fatalf("unexpected report: %+v", report)
	}
	report, err = Compare(baseline, groups("candidate", 95, 105, 100), 10)
	if err != nil || report.Verdict != "no_regression" {
		t.Fatalf("unchanged result: report=%+v err=%v", report, err)
	}
	report, err = Compare(baseline[:2], candidate[:2], 10)
	if err != nil || report.Verdict != "insufficient_data" {
		t.Fatalf("small sample result: report=%+v err=%v", report, err)
	}
}

func TestCompareRejectsInvalidGroupsAndThreshold(t *testing.T) {
	baseline, candidate := groups("base", 100, 100, 100), groups("candidate", 90, 90, 90)
	candidate[0].Profile = "other"
	report, err := Compare(baseline, candidate, 10)
	if err != nil || report.Verdict != "invalid_experiment" || !strings.Contains(report.Reason, "profiles") {
		t.Fatalf("incompatible groups: report=%+v err=%v", report, err)
	}
	if _, err := Compare(baseline, candidate, 0); err == nil {
		t.Fatal("accepted zero threshold")
	}
	baseline[0].TPS = math.NaN()
	report, err = Compare(baseline, groups("candidate", 90, 90, 90), 10)
	if err != nil || report.Verdict != "invalid_experiment" {
		t.Fatalf("invalid TPS: report=%+v err=%v", report, err)
	}
}
