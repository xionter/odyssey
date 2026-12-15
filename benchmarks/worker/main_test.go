package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/yandex/odyssey/benchmarks/worker/models"
	"github.com/yandex/odyssey/benchmarks/worker/parser"
)

const validOutput = "pgbench (17.0)\nprogress: 3.0 s, 40.0 tps, lat 1.0 ms stddev 0.1, 0 failed\nnumber of transactions actually processed: 120\nnumber of failed transactions: 0 (0.000%)\nduration: 3 s\nlatency average = 1.0 ms\ntps = 40.0 (without initial connection time)\n"

func artifactGroup(t *testing.T, ids ...uuid.UUID) string {
	t.Helper()
	dir, err := createArtifactGroup(filepath.Join(t.TempDir(), "artifacts"), uuid.New(), ids)
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func assertRaw(t *testing.T, dir string, id uuid.UUID, stdout, stderr string) {
	t.Helper()
	for name, want := range map[string]string{"stdout.log": stdout, "stderr.log": stderr} {
		path := filepath.Join(dir, id.String(), name)
		data, err := os.ReadFile(path)
		if err != nil || string(data) != want {
			t.Fatalf("%s: data = %q, err = %v; want %q", name, data, err, want)
		}
	}
}

func TestFileRawBeforeParse(t *testing.T) {
	for _, output := range []string{validOutput, "progress: invalid\n\x00original\r\n"} {
		id := uuid.New()
		dir := artifactGroup(t, id)
		parsed, err := parseFileResult(dir, id, []byte(output), time.Now().UTC())
		assertRaw(t, dir, id, output, "")
		if output == validOutput {
			if err != nil || parser.ValidateOutput(parsed, 3*time.Second) != nil {
				t.Fatalf("valid output rejected: %v, %+v", err, parsed)
			}
		} else if err == nil {
			t.Fatal("malformed output accepted")
		}
	}
}

func TestPersistValidationFailurePreservesParsed(t *testing.T) {
	parsed, err := parser.ParsePgbenchOutput(strings.NewReader(validOutput), time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	if persistResult(context.Background(), func(_ context.Context, _ uuid.UUID, result models.BenchmarkRunResult) error {
		calls++
		if result.ErrorMessage == nil || result.StartedAt == nil || result.TotalTransactions == nil || result.Summary.TPS == nil || len(result.Samples) != 1 {
			t.Fatalf("validation failure lost parsed result: %+v", result)
		}
		return nil
	}, uuid.New(), "file", parsed, nil, 30*time.Second) || calls != 1 {
		t.Fatal("validation failure succeeded or was not saved once")
	}
}
