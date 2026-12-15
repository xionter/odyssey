package parser

import (
	"bufio"
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/yandex/odyssey/benchmarks/worker/models"
)

type PgbenchOutput struct {
	Version           string
	Samples           []models.BenchmarkSample
	TotalTransactions *int64
	Summary           models.PgbenchSummary
}

const maxScannerTokenSize = 1024 * 1024

var versionValue = regexp.MustCompile(`^[1-9][0-9]*(?:\.[0-9]+)*(?: .+)?$`)

var progressLine = regexp.MustCompile(`^progress:\s+([0-9]+(?:\.[0-9]+)?)\s+s,\s+([0-9]+(?:\.[0-9]+)?)\s+tps,\s+lat\s+([0-9]+(?:\.[0-9]+)?)\s+ms\s+stddev\s+([0-9]+(?:\.[0-9]+)?)\s*,\s+([0-9]+)\s+failed$`)

func ParsePgbenchOutput(r io.Reader, runStart time.Time) (PgbenchOutput, error) {
	if r == nil {
		return PgbenchOutput{}, fmt.Errorf("parse pgbench output: nil reader")
	}
	if runStart.IsZero() {
		runStart = time.Now().UTC()
	}

	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), maxScannerTokenSize)
	result := PgbenchOutput{Samples: make([]models.BenchmarkSample, 0)}
	lineNumber := 0
	var previousElapsed float64
	seen := make(map[string]string)
	var requestedDuration, actualDuration *float64
	for scanner.Scan() {
		lineNumber++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "pgbench ") {
			if !strings.HasPrefix(line, "pgbench (") || !strings.HasSuffix(line, ")") {
				return PgbenchOutput{}, fmt.Errorf("parse pgbench output: line %d: malformed version header", lineNumber)
			}
			version := strings.TrimSuffix(strings.TrimPrefix(line, "pgbench ("), ")")
			if !versionValue.MatchString(version) {
				return PgbenchOutput{}, fmt.Errorf("parse pgbench output: line %d: invalid version %q", lineNumber, version)
			}
			if result.Version != "" && result.Version != version {
				return PgbenchOutput{}, fmt.Errorf("parse pgbench output: line %d: conflicting version headers", lineNumber)
			}
			result.Version = version
			continue
		}
		field, value, recognized, err := parseSummaryLine(line)
		if err != nil {
			return PgbenchOutput{}, fmt.Errorf("parse pgbench output: line %d: %w", lineNumber, err)
		}
		if recognized {
			if previous, exists := seen[field]; exists && previous != value {
				return PgbenchOutput{}, fmt.Errorf("parse pgbench output: line %d: contradictory %s", lineNumber, field)
			}
			seen[field] = value
			switch field {
			case "total", "failures":
				count, err := strconv.ParseInt(value, 10, 64)
				if err != nil || count < 0 {
					return PgbenchOutput{}, fmt.Errorf("parse pgbench output: line %d: invalid %s", lineNumber, field)
				}
				if field == "total" {
					result.TotalTransactions = &count
				} else {
					result.Summary.FailedTransactions = &count
				}
			case "duration", "actual duration", "latency", "tps":
				number, err := strconv.ParseFloat(value, 64)
				if err != nil || !finiteNonnegative(number) || ((field == "duration" || field == "actual duration") && number == 0) {
					return PgbenchOutput{}, fmt.Errorf("parse pgbench output: line %d: invalid %s", lineNumber, field)
				}
				switch field {
				case "duration":
					requestedDuration = &number
				case "actual duration":
					actualDuration = &number
				case "latency":
					result.Summary.LatencyAvgMS = &number
				case "tps":
					result.Summary.TPS = &number
					result.Summary.TPSDefinition = "without initial connection time"
				}
			}
			continue
		}
		matches := progressLine.FindStringSubmatch(line)
		if matches == nil {
			if strings.HasPrefix(line, "progress:") {
				return PgbenchOutput{}, fmt.Errorf("parse pgbench output: line %d: malformed progress line", lineNumber)
			}
			continue
		}
		elapsed, err := strconv.ParseFloat(matches[1], 64)
		if err != nil || !finiteNonnegative(elapsed) || elapsed <= 0 || elapsed >= float64(math.MaxInt64)/float64(time.Second) {
			return PgbenchOutput{}, fmt.Errorf("parse pgbench output: line %d: invalid elapsed time %q", lineNumber, matches[1])
		}
		tps, err := strconv.ParseFloat(matches[2], 64)
		if err != nil || !finiteNonnegative(tps) {
			return PgbenchOutput{}, fmt.Errorf("parse pgbench output: line %d: invalid tps %q", lineNumber, matches[2])
		}
		averageMS, err := strconv.ParseFloat(matches[3], 64)
		if err != nil || !finiteNonnegative(averageMS) {
			return PgbenchOutput{}, fmt.Errorf("parse pgbench output: line %d: invalid latency %q", lineNumber, matches[3])
		}
		stddevMS, err := strconv.ParseFloat(matches[4], 64)
		if err != nil || !finiteNonnegative(stddevMS) {
			return PgbenchOutput{}, fmt.Errorf("parse pgbench output: line %d: invalid latency stddev %q", lineNumber, matches[4])
		}
		failed, err := strconv.ParseInt(matches[5], 10, 64)
		if err != nil {
			return PgbenchOutput{}, fmt.Errorf("parse pgbench output: line %d: invalid failed transaction count %q", lineNumber, matches[5])
		}

		if len(result.Samples) > 0 && elapsed <= previousElapsed {
			return PgbenchOutput{}, fmt.Errorf("parse pgbench output: line %d: elapsed time is not increasing", lineNumber)
		}

		actualInterval := elapsed
		if len(result.Samples) > 0 {
			actualInterval = elapsed - previousElapsed
			if actualInterval <= 0 {
				return PgbenchOutput{}, fmt.Errorf("parse pgbench output: line %d: interval must be positive", lineNumber)
			}
		}
		transactionsFloat := tps * actualInterval
		if !finiteNonnegative(transactionsFloat) || math.Round(transactionsFloat) >= float64(math.MaxInt64) {
			return PgbenchOutput{}, fmt.Errorf("parse pgbench output: line %d: transaction count overflows int64", lineNumber)
		}
		transactions := int64(math.Round(transactionsFloat))
		meanUS := averageMS * 1000
		stddevUS := stddevMS * 1000
		latencySumFloat := meanUS * float64(transactions)
		latencySumSqFloat := (meanUS*meanUS + stddevUS*stddevUS) * float64(transactions)
		if !finiteNonnegative(latencySumFloat) || !finiteNonnegative(latencySumSqFloat) || math.Round(latencySumFloat) >= float64(math.MaxInt64) || math.Round(latencySumSqFloat) >= float64(math.MaxInt64) {
			return PgbenchOutput{}, fmt.Errorf("parse pgbench output: line %d: latency aggregate overflows int64", lineNumber)
		}
		latencySum := int64(math.Round(latencySumFloat))
		latencySumSq := int64(math.Round(latencySumSqFloat))
		intervalStart := runStart.Add(time.Duration((elapsed - actualInterval) * float64(time.Second)))
		result.Samples = append(result.Samples, models.BenchmarkSample{
			IntervalStart:      intervalStart,
			IntervalSeconds:    actualInterval,
			NumTransactions:    transactions,
			FailedTransactions: failed,
			LatencySumUS:       latencySum,
			LatencySumSqUS:     latencySumSq,
			LatencyMinUS:       nil,
			LatencyMaxUS:       nil,
			TPS:                tps,
			LatencyAvgMS:       float64Pointer(averageMS),
			LatencyStddevMS:    float64Pointer(stddevMS),
		})
		previousElapsed = elapsed
	}
	if err := scanner.Err(); err != nil {
		return PgbenchOutput{}, fmt.Errorf("parse pgbench output: read line %d: %w", lineNumber+1, err)
	}
	if len(result.Samples) == 0 {
		return PgbenchOutput{}, fmt.Errorf("parse pgbench output: no progress lines found")
	}

	if actualDuration != nil {
		result.Summary.DurationSeconds = actualDuration
		result.Summary.DurationSource = "actual"
	} else if requestedDuration != nil {
		result.Summary.DurationSeconds = requestedDuration
		result.Summary.DurationSource = "requested"
	}
	return result, nil
}

func ValidateOutput(output PgbenchOutput, duration time.Duration) error {
	if !versionValue.MatchString(output.Version) {
		return fmt.Errorf("validate pgbench output: missing or invalid version")
	}
	if len(output.Samples) == 0 {
		return fmt.Errorf("validate pgbench output: no samples")
	}
	if output.TotalTransactions == nil {
		return fmt.Errorf("validate pgbench output: missing final transaction count")
	}
	if duration <= 0 {
		return fmt.Errorf("validate pgbench output: expected duration must be positive")
	}
	if output.Summary.FailedTransactions == nil || *output.Summary.FailedTransactions != 0 {
		return fmt.Errorf("validate pgbench output: missing or nonzero final failed transaction count")
	}
	for name, value := range map[string]*float64{"duration": output.Summary.DurationSeconds, "TPS": output.Summary.TPS, "latency": output.Summary.LatencyAvgMS} {
		if value == nil || !finiteNonnegative(*value) || (name == "duration" && *value == 0) {
			return fmt.Errorf("validate pgbench output: missing or invalid final %s", name)
		}
	}
	if output.Summary.DurationSource != "requested" && output.Summary.DurationSource != "actual" {
		return fmt.Errorf("validate pgbench output: missing or unsupported duration source")
	}
	if output.Summary.TPSDefinition != "without initial connection time" {
		return fmt.Errorf("validate pgbench output: unsupported TPS definition")
	}
	var elapsed float64
	for i, sample := range output.Samples {
		if sample.IntervalSeconds <= 0 || math.IsNaN(sample.IntervalSeconds) || math.IsInf(sample.IntervalSeconds, 0) {
			return fmt.Errorf("validate pgbench output: sample %d: invalid interval", i+1)
		}
		elapsed += sample.IntervalSeconds
		if !finiteNonnegative(elapsed) || !finiteNonnegative(sample.TPS) || sample.LatencySumUS < 0 || sample.LatencySumSqUS < 0 {
			return fmt.Errorf("validate pgbench output: sample %d: invalid metrics", i+1)
		}
		for _, value := range []*float64{sample.LatencyAvgMS, sample.LatencyStddevMS} {
			if value != nil && !finiteNonnegative(*value) {
				return fmt.Errorf("validate pgbench output: sample %d: invalid latency", i+1)
			}
		}
		if sample.FailedTransactions != 0 {
			return fmt.Errorf("validate pgbench output: sample %d: %d failed transactions", i+1, sample.FailedTransactions)
		}
		if sample.NumTransactions < 0 {
			return fmt.Errorf("validate pgbench output: sample %d: negative transaction count", i+1)
		}
	}
	if *output.TotalTransactions <= 0 {
		return fmt.Errorf("validate pgbench output: no successful transactions")
	}
	tolerance := math.Max(1, duration.Seconds()*0.1)
	if math.Abs(*output.Summary.DurationSeconds-duration.Seconds()) > tolerance {
		return fmt.Errorf("validate pgbench output: final duration differs from expected %s", duration)
	}
	if math.Abs(elapsed-duration.Seconds()) > tolerance {
		return fmt.Errorf("validate pgbench output: duration %.3fs differs from expected %s by more than %.3fs", elapsed, duration, tolerance)
	}
	return nil
}

func ParsePgbenchOutputFile(path string, runStart time.Time) (PgbenchOutput, error) {
	file, err := os.Open(path)
	if err != nil {
		return PgbenchOutput{}, fmt.Errorf("open pgbench output %q: %w", path, err)
	}
	defer file.Close()
	return ParsePgbenchOutput(file, runStart)
}

func float64Pointer(value float64) *float64 { return &value }

func finiteNonnegative(value float64) bool {
	return value >= 0 && !math.IsNaN(value) && !math.IsInf(value, 0)
}

var summaryFields = []struct {
	prefix, field string
	pattern       *regexp.Regexp
}{
	{"number of transactions actually processed", "total", regexp.MustCompile(`^number of transactions actually processed:\s+([0-9]+)$`)},
	{"number of failed transactions", "failures", regexp.MustCompile(`^number of failed transactions:\s+([0-9]+) \(([0-9]+(?:\.[0-9]+)?)%\)$`)},
	{"duration actually processed", "actual duration", regexp.MustCompile(`^duration actually processed:\s+(\S+) s$`)},
	{"duration", "duration", regexp.MustCompile(`^duration:\s+(\S+) s$`)},
	{"latency average", "latency", regexp.MustCompile(`^latency average\s*=\s*(\S+) ms(?: \(including failures\))?$`)},
	{"tps", "tps", regexp.MustCompile(`^tps\s*=\s*(\S+) \(without initial connection time\)$`)},
}

func parseSummaryLine(line string) (string, string, bool, error) {
	for _, field := range summaryFields {
		if !strings.HasPrefix(line, field.prefix) {
			continue
		}
		matches := field.pattern.FindStringSubmatch(line)
		if matches == nil {
			return "", "", true, fmt.Errorf("malformed %s", field.field)
		}
		if field.field == "failures" {
			percentage, err := strconv.ParseFloat(matches[2], 64)
			if err != nil || !finiteNonnegative(percentage) || percentage > 100 {
				return "", "", true, fmt.Errorf("invalid failure percentage")
			}
		}
		return field.field, matches[1], true, nil
	}
	return "", "", false, nil
}
