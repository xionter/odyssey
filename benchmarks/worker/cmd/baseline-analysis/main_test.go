package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/yandex/odyssey/benchmarks/worker/analysis"
)

func TestParseUUIDs(t *testing.T) {
	const first = "11111111-1111-4111-8111-111111111111"
	const second = "22222222-2222-4222-8222-222222222222"
	ids, err := parseUUIDs(" " + first + ", " + second + " ")
	if err != nil || len(ids) != 2 || ids[0] != uuid.MustParse(first) || ids[1] != uuid.MustParse(second) {
		t.Fatalf("parseUUIDs = %v, %v", ids, err)
	}
	for _, input := range []string{"", " ", "not-a-uuid", first + ",", "," + second} {
		if _, err := parseUUIDs(input); err == nil {
			t.Errorf("parseUUIDs(%q) succeeded", input)
		}
	}
}

func TestRunRejectsInvalidInputBeforeDatabase(t *testing.T) {
	t.Setenv("RESULTS_DATABASE_URL", "")
	const first = "11111111-1111-4111-8111-111111111111"
	const second = "22222222-2222-4222-8222-222222222222"
	for _, test := range []struct {
		name string
		args []string
		want string
	}{
		{"missing candidate", nil, "candidate:"},
		{"invalid baseline", []string{"-baseline", "not-a-uuid", "-candidate", second}, "baseline:"},
		{"candidate only missing threshold", []string{"-candidate", second}, "threshold percent"},
		{"candidate only missing database", []string{"-candidate", second, "-threshold-percent", "5"}, "RESULTS_DATABASE_URL is required"},
		{"candidate only duplicate", []string{"-candidate", second + "," + second}, "duplicate group ID"},
		{"baseline without candidate", []string{"-baseline", first}, "candidate:"},
		{"missing threshold", []string{"-baseline", first, "-candidate", second}, "threshold percent"},
		{"invalid threshold", []string{"-baseline", first, "-candidate", second, "-threshold-percent", "NaN"}, "threshold percent"},
		{"duplicate within side", []string{"-baseline", first + "," + first, "-candidate", second}, "duplicate group ID"},
		{"duplicate across sides", []string{"-baseline", first, "-candidate", first}, "duplicate group ID"},
		{"missing database", []string{"-baseline", first, "-candidate", second, "-threshold-percent", "5"}, "RESULTS_DATABASE_URL is required"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := run(test.args, &stdout, &stderr); code != 4 {
				t.Fatalf("exit code = %d, stderr = %q", code, stderr.String())
			}
			if stdout.Len() != 0 || !strings.Contains(stderr.String(), test.want) {
				t.Fatalf("stdout = %q, stderr = %q; want %q", stdout.String(), stderr.String(), test.want)
			}
		})
	}
}

func TestCompareCandidate(t *testing.T) {
	groups := func(commit string, count int) []analysis.Group {
		result := make([]analysis.Group, count)
		for i := range result {
			result[i] = analysis.Group{ID: uuid.New(), Commit: commit, Profile: "profile", TPS: 100, Valid: true}
		}
		return result
	}
	for _, test := range []struct {
		name          string
		history       []analysis.Group
		baselineCount int
		verdict       string
	}{
		{"no history", nil, 0, "insufficient_data"},
		{"sufficient baseline", groups("old", 3), 3, "no_regression"},
		{"latest commit only", append(groups("older", 4), groups("latest", 3)...), 3, "no_regression"},
	} {
		t.Run(test.name, func(t *testing.T) {
			candidate := groups("candidate", 3)
			calls := 0
			report, err := compareCandidate(context.Background(), candidate, 5, func(ctx context.Context, first analysis.Group) ([]analysis.Group, error) {
				calls++
				if first != candidate[0] {
					t.Fatalf("history candidate = %+v", first)
				}
				return test.history, nil
			})
			if err != nil || calls != 1 || report.Verdict != test.verdict || len(report.Baseline) != test.baselineCount {
				t.Fatalf("report = %+v, err = %v, history calls = %d", report, err, calls)
			}
			if report.Algorithm != "ed_pelt" || report.ThresholdPercent != 5 || len(report.Candidate) != 3 {
				t.Fatalf("report metadata = %+v", report)
			}
			if len(test.history) == 0 && report.Reason != "no compatible history" {
				t.Fatalf("reason = %q", report.Reason)
			}
			if test.baselineCount > 0 && report.Baseline[0].ID != test.history[len(test.history)-test.baselineCount].ID {
				t.Fatalf("baseline is not the latest contiguous suffix: %+v", report.Baseline)
			}
			if report.EDPELT != nil && len(report.EDPELT.History) != len(test.history) {
				t.Fatalf("ED-PELT history = %+v", report.EDPELT.History)
			}
		})
	}
}
