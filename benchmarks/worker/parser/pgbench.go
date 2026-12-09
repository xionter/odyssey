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
}

const maxScannerTokenSize = 1024 * 1024

var progressLine = regexp.MustCompile(`^progress:\s+([0-9]+(?:\.[0-9]+)?)\s+s,\s+([0-9]+(?:\.[0-9]+)?)\s+tps,\s+lat\s+([0-9]+(?:\.[0-9]+)?)\s+ms\s+stddev\s+([0-9]+(?:\.[0-9]+)?)\s*,\s+([0-9]+)\s+failed$`)
var totalTransactionsLine = regexp.MustCompile(`^number of transactions actually processed:\s+([0-9]+)$`)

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
	for scanner.Scan() {
		lineNumber++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "pgbench (") && strings.HasSuffix(line, ")") {
			result.Version = strings.TrimSuffix(strings.TrimPrefix(line, "pgbench ("), ")")
			continue
		}
		if matches := totalTransactionsLine.FindStringSubmatch(line); matches != nil {
			value, err := strconv.ParseInt(matches[1], 10, 64)
			if err != nil {
				return PgbenchOutput{}, fmt.Errorf("parse pgbench output: line %d: invalid total transaction count %q", lineNumber, matches[1])
			}
			result.TotalTransactions = &value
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
		if err != nil || elapsed <= 0 {
			return PgbenchOutput{}, fmt.Errorf("parse pgbench output: line %d: invalid elapsed time %q", lineNumber, matches[1])
		}
		tps, err := strconv.ParseFloat(matches[2], 64)
		if err != nil || tps < 0 {
			return PgbenchOutput{}, fmt.Errorf("parse pgbench output: line %d: invalid tps %q", lineNumber, matches[2])
		}
		averageMS, err := strconv.ParseFloat(matches[3], 64)
		if err != nil || averageMS < 0 {
			return PgbenchOutput{}, fmt.Errorf("parse pgbench output: line %d: invalid latency %q", lineNumber, matches[3])
		}
		stddevMS, err := strconv.ParseFloat(matches[4], 64)
		if err != nil || stddevMS < 0 {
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
		if transactionsFloat > math.MaxInt64 {
			return PgbenchOutput{}, fmt.Errorf("parse pgbench output: line %d: transaction count overflows int64", lineNumber)
		}
		transactions := int64(math.Round(transactionsFloat))
		meanUS := averageMS * 1000
		stddevUS := stddevMS * 1000
		latencySumFloat := meanUS * float64(transactions)
		latencySumSqFloat := (meanUS*meanUS + stddevUS*stddevUS) * float64(transactions)
		if latencySumFloat > math.MaxInt64 || latencySumSqFloat > math.MaxInt64 {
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

	return result, nil
}

func ValidateOutput(output PgbenchOutput, duration time.Duration) error {
	if strings.TrimSpace(output.Version) == "" {
		return fmt.Errorf("validate pgbench output: missing version")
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
	var elapsed float64
	for i, sample := range output.Samples {
		if sample.IntervalSeconds <= 0 || math.IsNaN(sample.IntervalSeconds) || math.IsInf(sample.IntervalSeconds, 0) {
			return fmt.Errorf("validate pgbench output: sample %d: invalid interval", i+1)
		}
		elapsed += sample.IntervalSeconds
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
