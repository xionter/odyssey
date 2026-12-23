package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/yandex/odyssey/benchmarks/worker/analysis"
	"github.com/yandex/odyssey/benchmarks/worker/storage"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("baseline-analysis", flag.ContinueOnError)
	flags.SetOutput(stderr)
	baselineList := flags.String("baseline", "", "Optional comma-separated baseline group UUIDs (defaults to latest compatible commit in history)")
	candidateList := flags.String("candidate", "", "Required comma-separated candidate group UUIDs")
	threshold := flags.Float64("threshold-percent", 0, "Required regression threshold, strictly between 0 and 100")
	databaseURL := flags.String("database-url", os.Getenv("RESULTS_DATABASE_URL"), "Results database URL (defaults to RESULTS_DATABASE_URL)")
	output := flags.String("output", "", "Write JSON to this file (mode 0600) instead of stdout")
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 4
	}
	fail := func(err error) int {
		fmt.Fprintln(stderr, err)
		return 4
	}
	if flags.NArg() != 0 {
		return fail(fmt.Errorf("unexpected positional arguments: %v", flags.Args()))
	}
	var baselineIDs []uuid.UUID
	if *baselineList != "" {
		var err error
		baselineIDs, err = parseUUIDs(*baselineList)
		if err != nil {
			return fail(fmt.Errorf("baseline: %w", err))
		}
	}
	candidateIDs, err := parseUUIDs(*candidateList)
	if err != nil {
		return fail(fmt.Errorf("candidate: %w", err))
	}
	seen := make(map[uuid.UUID]bool, len(baselineIDs)+len(candidateIDs))
	for _, ids := range [][]uuid.UUID{baselineIDs, candidateIDs} {
		for _, id := range ids {
			if seen[id] {
				return fail(fmt.Errorf("duplicate group ID: %s", id))
			}
			seen[id] = true
		}
	}
	if math.IsNaN(*threshold) || math.IsInf(*threshold, 0) || *threshold <= 0 || *threshold >= 100 {
		return fail(fmt.Errorf("threshold percent must be finite and between 0 and 100 exclusive"))
	}
	if strings.TrimSpace(*databaseURL) == "" {
		return fail(fmt.Errorf("-database-url or RESULTS_DATABASE_URL is required"))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	repository, err := storage.New(ctx, *databaseURL)
	if err != nil {
		return fail(err)
	}
	defer repository.Close()
	if err := repository.EnsureSchema(ctx); err != nil {
		return fail(err)
	}
	candidate, err := repository.LoadChronologicalGroups(ctx, candidateIDs)
	if err != nil {
		return fail(fmt.Errorf("load candidate: %w", err))
	}
	var report analysis.Report
	if len(baselineIDs) == 0 {
		report, err = compareCandidate(ctx, candidate, *threshold, repository.LoadHistory)
	} else {
		var baseline []analysis.Group
		baseline, err = repository.LoadChronologicalGroups(ctx, baselineIDs)
		if err != nil {
			return fail(fmt.Errorf("load baseline: %w", err))
		}
		report, err = analysis.Compare(baseline, candidate, *threshold)
		if err == nil && (report.Verdict == "regression" || report.Verdict == "no_regression") {
			var history []analysis.Group
			history, err = repository.LoadHistory(ctx, candidate[0])
			if err == nil {
				err = analysis.CheckHistory(&report, history)
			}
		}
	}
	if err != nil {
		return fail(err)
	}
	comparisonID, err := repository.SaveComparison(ctx, report)
	if err != nil {
		return fail(err)
	}
	result := struct {
		ID     uuid.UUID       `json:"comparison_id"`
		Report analysis.Report `json:"report"`
	}{ID: comparisonID, Report: report}
	if *output == "" {
		if err := json.NewEncoder(stdout).Encode(result); err != nil {
			return fail(fmt.Errorf("write JSON to stdout: %w", err))
		}
	} else {
		file, err := os.OpenFile(*output, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
		if err != nil {
			return fail(fmt.Errorf("open output file: %w", err))
		}
		if err := file.Chmod(0600); err != nil {
			file.Close()
			return fail(fmt.Errorf("set output permissions: %w", err))
		}
		writeErr := json.NewEncoder(file).Encode(result)
		closeErr := file.Close()
		if writeErr != nil {
			return fail(fmt.Errorf("write JSON file: %w", writeErr))
		}
		if closeErr != nil {
			return fail(fmt.Errorf("close output file: %w", closeErr))
		}
	}
	switch report.Verdict {
	case "no_regression":
		return 0
	case "regression":
		return 1
	case "insufficient_data":
		return 2
	case "invalid_experiment":
		return 3
	default:
		return fail(fmt.Errorf("unknown comparison verdict: %q", report.Verdict))
	}
}

func compareCandidate(ctx context.Context, candidate []analysis.Group, threshold float64, loadHistory func(context.Context, analysis.Group) ([]analysis.Group, error)) (analysis.Report, error) {
	report := analysis.Report{Algorithm: "ed_pelt", Candidate: candidate, ThresholdPercent: threshold}
	if len(candidate) == 0 {
		return report, fmt.Errorf("candidate groups are required")
	}
	for _, group := range candidate {
		switch {
		case !group.Valid:
			report.Reason = "group is marked invalid"
		case group.Profile == "" || group.Profile != candidate[0].Profile:
			report.Reason = "profiles must be nonempty and identical across all groups"
		case group.Commit == "" || group.Commit != candidate[0].Commit:
			report.Reason = "commits must be nonempty and homogeneous within each side"
		case group.TPS <= 0 || math.IsNaN(group.TPS) || math.IsInf(group.TPS, 0):
			report.Reason = "TPS must be positive and finite"
		}
		if report.Reason != "" {
			report.Verdict = "invalid_experiment"
			return report, nil
		}
	}
	history, err := loadHistory(ctx, candidate[0])
	if err != nil {
		return report, err
	}
	if len(history) == 0 {
		report.Verdict = "insufficient_data"
		report.Reason = "no compatible history"
		return report, nil
	}
	start := len(history) - 1
	for start > 0 && history[start-1].Commit == history[len(history)-1].Commit {
		start--
	}
	report, err = analysis.Compare(history[start:], candidate, threshold)
	if err == nil {
		err = analysis.CheckHistory(&report, history)
	}
	return report, err
}

func parseUUIDs(value string) ([]uuid.UUID, error) {
	if strings.TrimSpace(value) == "" {
		return nil, fmt.Errorf("group UUIDs are required")
	}
	parts := strings.Split(value, ",")
	ids := make([]uuid.UUID, 0, len(parts))
	for _, part := range parts {
		id, err := uuid.Parse(strings.TrimSpace(part))
		if err != nil {
			return nil, fmt.Errorf("invalid group UUID %q: %w", part, err)
		}
		ids = append(ids, id)
	}
	return ids, nil
}
