package parser

import (
	"errors"
	"math"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/yandex/odyssey/benchmarks/worker/models"
)

func TestParsePgbenchOutput(t *testing.T) {
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	progress := "pgbench (17.2)\nprogress: 1.0 s, 10.4 tps, lat 0.2 ms stddev 0.1, 0 failed\nprogress: 2.5 s, 20.2 tps, lat 0.3 ms stddev 0.2, 3 failed\n"
	baseline, err := ParsePgbenchOutput(strings.NewReader(progress), start)
	if err != nil {
		t.Fatal(err)
	}
	if baseline.Version != "17.2" || baseline.TotalTransactions != nil || len(baseline.Samples) != 2 {
		t.Fatalf("unexpected output: %+v", baseline)
	}
	first, last := baseline.Samples[0], baseline.Samples[1]
	if first.IntervalStart != start || first.IntervalSeconds != 1 || first.NumTransactions != 10 || first.TPS != 10.4 || first.FailedTransactions != 0 || first.LatencySumUS != 2000 || first.LatencySumSqUS != 500000 {
		t.Fatalf("unexpected first sample: %+v", first)
	}
	if last.IntervalStart != start.Add(time.Second) || last.IntervalSeconds != 1.5 || last.NumTransactions != 30 || last.TPS != 20.2 || last.FailedTransactions != 3 || last.LatencySumUS != 9000 || last.LatencySumSqUS != 3900000 {
		t.Fatalf("unexpected last sample: %+v", last)
	}
	for _, total := range []string{"0", "1", "43", "1000", "9223372036854775807"} {
		t.Run("total="+total, func(t *testing.T) {
			output, err := ParsePgbenchOutput(strings.NewReader(progress+"number of transactions actually processed: "+total+"\n"), start)
			if err != nil {
				t.Fatal(err)
			}
			wantTotal, err := strconv.ParseInt(total, 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			if output.TotalTransactions == nil || *output.TotalTransactions != wantTotal || !reflect.DeepEqual(output.Samples, baseline.Samples) {
				t.Fatalf("total changed progress samples: %+v", output)
			}
		})
	}
}

func TestParsePgbenchOutputErrors(t *testing.T) {
	for _, output := range []string{
		"", "pgbench (17.2)\n", "progress: malformed",
		"progress: 0 s, 1 tps, lat 0 ms stddev 0, 0 failed",
		"progress: 1 s, 1 tps, lat 0 ms stddev 0, 9223372036854775808 failed",
		"number of transactions actually processed: 9223372036854775808",
		"progress: 1 s, 1 tps, lat 0 ms stddev 0, 0 failed\nprogress: 1 s, 1 tps, lat 0 ms stddev 0, 0 failed",
		"progress: 2 s, 1 tps, lat 0 ms stddev 0, 0 failed\nprogress: 1 s, 1 tps, lat 0 ms stddev 0, 0 failed",
	} {
		t.Run(output, func(t *testing.T) {
			if _, err := ParsePgbenchOutput(strings.NewReader(output), time.Time{}); err == nil {
				t.Fatal("expected parsing error")
			}
		})
	}
	if _, err := ParsePgbenchOutput(nil, time.Time{}); err == nil {
		t.Fatal("expected nil reader error")
	}
	readError := errors.New("read failed")
	if _, err := ParsePgbenchOutput(errorReader{readError}, time.Time{}); !errors.Is(err, readError) {
		t.Fatalf("expected reader error, got %v", err)
	}
}

type errorReader struct{ err error }

func (r errorReader) Read([]byte) (int, error) { return 0, r.err }

func TestValidateOutputTotalTransactions(t *testing.T) {
	for _, test := range []struct {
		name         string
		total        int64
		transactions int64
		valid        bool
	}{
		{name: "rounded samples without successes", total: 1, valid: true},
		{name: "total without successes", total: 0, transactions: 1},
		{name: "negative total", total: -1, transactions: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			output := PgbenchOutput{
				Version:           "17.2",
				Samples:           []models.BenchmarkSample{{IntervalSeconds: 1, NumTransactions: test.transactions}},
				TotalTransactions: &test.total,
				Summary:           validSummary(1),
			}
			if err := ValidateOutput(output, time.Second); (err == nil) != test.valid {
				t.Fatalf("valid = %v, error = %v", test.valid, err)
			}
		})
	}
}

func TestValidateOutputWithFailures(t *testing.T) {
	output, err := ParsePgbenchOutput(strings.NewReader("pgbench (17.2)\nprogress: 1 s, 10 tps, lat 1 ms stddev 0, 1 failed\nnumber of transactions actually processed: 10\n"), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateOutput(output, time.Second); err == nil {
		t.Fatal("expected validation to reject failed transactions")
	}
}

func TestValidateOutputRequiresSummary(t *testing.T) {
	output, err := ParsePgbenchOutput(strings.NewReader("pgbench (17.2)\nprogress: 10 s, 100 tps, lat 1 ms stddev 0, 0 failed\n"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateOutput(output, 10*time.Second); err == nil {
		t.Fatal("accepted truncated output without summary")
	}
}

func TestValidateOutput(t *testing.T) {
	for _, test := range []struct {
		name    string
		version string
		samples []models.BenchmarkSample

		expected time.Duration
		valid    bool
	}{
		{name: "negative expected duration", version: "17.2", samples: []models.BenchmarkSample{{IntervalSeconds: 1, NumTransactions: 1}}, expected: -time.Second},
		{name: "zero expected duration", version: "17.2", samples: []models.BenchmarkSample{{IntervalSeconds: 1, NumTransactions: 1}}},
		{name: "zero interval", version: "17.2", samples: []models.BenchmarkSample{{NumTransactions: 1}}, expected: time.Second},
		{name: "negative interval", version: "17.2", samples: []models.BenchmarkSample{{IntervalSeconds: -1, NumTransactions: 1}}, expected: time.Second},
		{name: "nan interval", version: "17.2", samples: []models.BenchmarkSample{{IntervalSeconds: math.NaN(), NumTransactions: 1}}, expected: time.Second},
		{name: "infinite interval", version: "17.2", samples: []models.BenchmarkSample{{IntervalSeconds: math.Inf(1), NumTransactions: 1}}, expected: time.Second},
		{name: "negative transactions", version: "17.2", samples: []models.BenchmarkSample{{IntervalSeconds: 1, NumTransactions: -1}}, expected: time.Second},
		{name: "valid", version: "17.2", samples: []models.BenchmarkSample{{IntervalSeconds: 5, NumTransactions: 1}, {IntervalSeconds: 5, NumTransactions: 2}}, expected: 10 * time.Second, valid: true},
		{name: "missing version", samples: []models.BenchmarkSample{{IntervalSeconds: 10, NumTransactions: 1}}, expected: 10 * time.Second},
		{name: "blank version", version: "  ", samples: []models.BenchmarkSample{{IntervalSeconds: 10, NumTransactions: 1}}, expected: 10 * time.Second},
		{name: "no samples", version: "17.2", expected: 10 * time.Second},
		{name: "no successes", version: "17.2", samples: []models.BenchmarkSample{{IntervalSeconds: 10}}, expected: 10 * time.Second},
		{name: "failed transactions", version: "17.2", samples: []models.BenchmarkSample{{IntervalSeconds: 10, NumTransactions: 1, FailedTransactions: 2}}, expected: 10 * time.Second},
		{name: "minimum tolerance lower boundary", version: "17.2", samples: []models.BenchmarkSample{{IntervalSeconds: 4, NumTransactions: 1}}, expected: 5 * time.Second, valid: true},
		{name: "minimum tolerance upper boundary", version: "17.2", samples: []models.BenchmarkSample{{IntervalSeconds: 6, NumTransactions: 1}}, expected: 5 * time.Second, valid: true},
		{name: "too short", version: "17.2", samples: []models.BenchmarkSample{{IntervalSeconds: 3.99, NumTransactions: 1}}, expected: 5 * time.Second},
		{name: "too long", version: "17.2", samples: []models.BenchmarkSample{{IntervalSeconds: 6.01, NumTransactions: 1}}, expected: 5 * time.Second},
		{name: "ten percent lower boundary", version: "17.2", samples: []models.BenchmarkSample{{IntervalSeconds: 90, NumTransactions: 1}}, expected: 100 * time.Second, valid: true},
		{name: "ten percent upper boundary", version: "17.2", samples: []models.BenchmarkSample{{IntervalSeconds: 110, NumTransactions: 1}}, expected: 100 * time.Second, valid: true},
		{name: "outside ten percent", version: "17.2", samples: []models.BenchmarkSample{{IntervalSeconds: 110.01, NumTransactions: 1}}, expected: 100 * time.Second},
	} {
		t.Run(test.name, func(t *testing.T) {
			total := int64(0)
			for _, sample := range test.samples {
				total += sample.NumTransactions
			}
			err := ValidateOutput(PgbenchOutput{Version: test.version, Samples: test.samples, TotalTransactions: &total, Summary: validSummary(sumIntervals(test.samples))}, test.expected)
			if (err == nil) != test.valid {
				t.Fatalf("valid = %v, error = %v", test.valid, err)
			}
		})
	}
}

func validSummary(seconds float64) models.PgbenchSummary {
	zero := int64(0)
	return models.PgbenchSummary{FailedTransactions: &zero, DurationSeconds: &seconds, DurationSource: "requested", TPS: float64Pointer(1), TPSDefinition: "without initial connection time", LatencyAvgMS: float64Pointer(1)}
}

func sumIntervals(samples []models.BenchmarkSample) float64 {
	var seconds float64
	for _, sample := range samples {
		seconds += sample.IntervalSeconds
	}
	return seconds
}

func TestPG16Summary(t *testing.T) {
	const text = `pgbench (16.16 (Ubuntu 16.16-0ubuntu0.24.04.1), server 16.15)
duration: 60 s
number of transactions actually processed: 13686
number of failed transactions: 0 (0.000%)
latency average = 17.533 ms
tps = 228.086581 (without initial connection time)
progress: 30.0 s, 230.4 tps, lat 17.412 ms stddev 11.347, 0 failed
progress: 60.0 s, 226.4 tps, lat 17.648 ms stddev 12.097, 0 failed
`
	output, err := ParsePgbenchOutput(strings.NewReader(text), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateOutput(output, time.Minute); err != nil {
		t.Fatal(err)
	}
	if *output.TotalTransactions != 13686 || *output.Summary.FailedTransactions != 0 || *output.Summary.DurationSeconds != 60 || *output.Summary.TPS != 228.086581 || *output.Summary.LatencyAvgMS != 17.533 {
		t.Fatalf("unexpected summary: %+v", output)
	}
}

func TestSummaryParsingAndValidation(t *testing.T) {
	base := "pgbench (18.7)\nprogress: 5 s, 1 tps, lat 1 ms stddev 0, 0 failed\nprogress: 10 s, 1 tps, lat 1 ms stddev 0, 0 failed\nnumber of transactions actually processed: 10\nnumber of failed transactions: 0 (0.000%)\nduration: 10 s\nlatency average = 1 ms\ntps = 1 (without initial connection time)\n"
	for _, test := range []struct {
		name, text                  string
		parseError, validationError bool
	}{
		{name: "complete", text: base},
		{name: "actual preferred", text: strings.ReplaceAll(base, "duration: 10 s", "duration: 999 s") + "duration actually processed: 10 s\n"},
		{name: "final failures", text: strings.ReplaceAll(base, "transactions: 0 (0.000%)", "transactions: 1 (1.000%)"), validationError: true},
		{name: "missing failures", text: strings.ReplaceAll(base, "number of failed transactions: 0 (0.000%)\n", ""), validationError: true},
		{name: "zero requested duration", text: strings.ReplaceAll(base, "duration: 10 s", "duration: 0 s"), parseError: true},
		{name: "malformed tps", text: strings.ReplaceAll(base, "tps = 1 (", "tps = NaN ("), parseError: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			output, err := ParsePgbenchOutput(strings.NewReader(test.text), time.Time{})
			if (err != nil) != test.parseError {
				t.Fatalf("parse: %v", err)
			}
			if err != nil {
				if !reflect.DeepEqual(output, PgbenchOutput{}) {
					t.Fatalf("parse error retained typed output: %+v", output)
				}
				return
			}
			if err := ValidateOutput(output, 10*time.Second); (err != nil) != test.validationError {
				t.Fatalf("validate: %v", err)
			}
		})
	}
}
