package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	workerapi "github.com/yandex/odyssey/benchmarks/worker/api"
	"github.com/yandex/odyssey/benchmarks/worker/internal/client"
	"github.com/yandex/odyssey/benchmarks/worker/models"
	"github.com/yandex/odyssey/benchmarks/worker/parser"
	"github.com/yandex/odyssey/benchmarks/worker/storage"
)

const defaultDatabaseURL = "postgres://benchmarks:benchmarks@127.0.0.1:5433/benchmarks?sslmode=disable"

func main() {
	artifactsDir := flag.String("artifacts-dir", "./benchmark-artifacts", "raw benchmark output directory")
	inputPath := flag.String("input", "", "pgbench output file for local file mode")
	databaseURL := flag.String("database-url", os.Getenv("RESULTS_DATABASE_URL"), "results database URL")
	scenario := flag.String("scenario", "pgbench", "benchmark scenario name")
	endpoint := flag.String("endpoint", "odyssey", "benchmark endpoint: odyssey or direct-pg")
	stand := flag.String("stand", "", "benchmark stand identifier")
	odysseyConfig := flag.String("odyssey-config", "", "effective Odyssey configuration snapshot")
	postgresConfig := flag.String("postgres-config", "", "effective PostgreSQL configuration snapshot")
	startTime := flag.String("started-at", "", "measurement start in RFC3339Nano for file import")
	commitHash := flag.String("commit-hash", "", "tested commit hash")
	agentList := flag.String("agents", "", "comma-separated load generator gRPC addresses")
	host := flag.String("host", "127.0.0.1", "Odyssey host")
	port := flag.Uint("port", 6432, "Odyssey port")
	db := flag.String("db", "", "target database")
	user := flag.String("user", "", "target PostgreSQL user")
	clients := flag.Uint("clients", 1, "pgbench clients per load generator")
	duration := flag.Uint("duration", 1, "pgbench duration in seconds")
	progress := flag.Uint("progress", 1, "pgbench progress interval in seconds")
	poll := flag.Duration("poll", 200*time.Millisecond, "agent status polling interval")
	flag.Parse()

	if *databaseURL == "" {
		*databaseURL = defaultDatabaseURL
	}
	if *agentList == "" && *inputPath == "" {
		fatal(fmt.Errorf("either -agents or -input is required"))
	}
	if *agentList != "" && (*db == "" || *user == "") {
		fatal(fmt.Errorf("-db and -user are required in gRPC mode"))
	}
	agents, err := parseAgents(*agentList)
	if err != nil {
		fatal(err)
	}
	run, err := readRun(*commitHash, *stand, *odysseyConfig, *postgresConfig)
	if err != nil {
		fatal(err)
	}
	if *scenario != "pgbench" {
		fatal(fmt.Errorf("only pgbench is supported"))
	}
	if *endpoint != "odyssey" && *endpoint != "direct-pg" {
		fatal(fmt.Errorf("endpoint must be odyssey or direct-pg"))
	}
	if *duration == 0 || *duration > 86400 {
		fatal(fmt.Errorf("duration must be between 1 and 86400"))
	}
	var fileStart time.Time
	if *agentList == "" {
		fileStart, err = time.Parse(time.RFC3339Nano, *startTime)
		if err != nil {
			fatal(fmt.Errorf("file import requires -started-at in RFC3339Nano: %w", err))
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	repository, err := storage.New(ctx, *databaseURL)
	if err != nil {
		fatal(err)
	}
	defer repository.Close()
	if err := repository.EnsureSchema(ctx); err != nil {
		fatal(err)
	}

	run.RunGroupID = uuid.New()
	run.Scenario = *scenario
	run.Endpoint = *endpoint
	run.Status = "running"
	run.PgbenchArgs = map[string]any{
		"clients": *clients, "duration": *duration, "progress": *progress,
		"host": *host, "port": *port, "db": *db, "user": *user,
		"warmup_seconds": 0, "protocol": "simple", "workload": "tpcb-like",
	}
	expected := time.Duration(*duration) * time.Second

	if *agentList == "" {
		data, err := os.ReadFile(*inputPath)
		if err != nil {
			fatal(err)
		}
		runIDs, err := repository.CreateRuns(ctx, run, []string{"file"})
		if err != nil {
			fatal(err)
		}
		groupDir, err := createArtifactGroup(*artifactsDir, run.RunGroupID, runIDs)
		if err != nil {
			failRun(repository, runIDs[0], err)
			fatal(err)
		}
		parsed, err := parseFileResult(groupDir, runIDs[0], data, fileStart)
		if !saveResult(ctx, repository, runIDs[0], "file", parsed, err, expected) {
			os.Exit(1)
		}
		return
	}

	generators := make([]client.Generator, len(agents))
	for i, address := range agents {
		connection, err := grpc.NewClient(address, grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			fatal(fmt.Errorf("connect to load generator %q: %w", address, err))
		}
		defer connection.Close()
		generators[i] = client.Generator{Address: address, Client: workerapi.NewLoadGeneratorClient(connection)}
		if err := client.CheckReachable(ctx, generators[i]); err != nil {
			fatal(err)
		}
	}
	if err := checkTarget(ctx, *host, *port, *db, *user); err != nil {
		fatal(err)
	}
	runIDs, err := repository.CreateRuns(ctx, run, agents)
	if err != nil {
		fatal(err)
	}
	groupDir, err := createArtifactGroup(*artifactsDir, run.RunGroupID, runIDs)
	if err != nil {
		for _, id := range runIDs {
			failRun(repository, id, err)
		}
		fatal(err)
	}
	for i := range generators {
		generators[i].RunID = runIDs[i].String()
	}
	results, runErr := client.RunMany(ctx, generators, client.RunRequest{
		Scenario: *scenario, Host: *host, Port: uint32(*port), DB: *db, User: *user,
		Clients: uint32(*clients), Duration: uint32(*duration), Progress: uint32(*progress), PollInterval: *poll,
	})
	if runErr != nil {
		fmt.Fprintln(os.Stderr, runErr)
	}
	saveCtx, cancelSave := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancelSave()
	ok := processResults(generators, results, runErr, groupDir, func(id uuid.UUID, agent string, parsed parser.PgbenchOutput, err error) bool {
		return saveResult(saveCtx, repository, id, agent, parsed, err, expected)
	})
	if !ok {
		os.Exit(1)
	}
}

func parseAgents(list string) ([]string, error) {
	if list == "" {
		return nil, nil
	}
	seen := map[string]bool{}
	var agents []string
	for _, address := range strings.Split(list, ",") {
		address = strings.TrimSpace(address)
		if _, _, err := net.SplitHostPort(address); err != nil {
			return nil, fmt.Errorf("invalid load generator address %q: %w", address, err)
		}
		if seen[address] {
			return nil, fmt.Errorf("duplicate load generator address %q", address)
		}
		seen[address] = true
		agents = append(agents, address)
	}
	return agents, nil
}

func parseFileResult(groupDir string, runID uuid.UUID, data []byte, startedAt time.Time) (parser.PgbenchOutput, error) {
	if err := writeRaw(groupDir, runID, string(data), ""); err != nil {
		return parser.PgbenchOutput{}, err
	}
	return parser.ParsePgbenchOutput(strings.NewReader(string(data)), startedAt)
}

func processResults(generators []client.Generator, results []client.GeneratorResult, runErr error, groupDir string, save func(uuid.UUID, string, parser.PgbenchOutput, error) bool) bool {
	if len(results) != len(generators) {
		runErr = errors.Join(runErr, fmt.Errorf("got %d results for %d generators", len(results), len(generators)))
	}
	ok := runErr == nil
	for i, generator := range generators {
		id := uuid.MustParse(generator.RunID)
		var parsed parser.PgbenchOutput
		var err error
		if i < len(results) {
			result := results[i]
			err = writeRaw(groupDir, id, result.Result.Stdout, result.Result.Stderr)
			if err == nil {
				parsed, err = parseResult(result)
			}
		}
		err = errors.Join(err, runErr)
		if !save(id, generator.Address, parsed, err) || err != nil {
			ok = false
		}
	}
	return ok
}

func parseResult(result client.GeneratorResult) (parser.PgbenchOutput, error) {
	if result.Err != nil {
		return parser.PgbenchOutput{}, result.Err
	}
	if result.Result.State != "finished" {
		return parser.PgbenchOutput{}, fmt.Errorf("load generator finished with state %q: %s", result.Result.State, result.Result.Error)
	}
	if result.Result.ExitCode != 0 {
		return parser.PgbenchOutput{}, fmt.Errorf("pgbench exited with code %d: %s", result.Result.ExitCode, result.Result.Error)
	}
	if result.Result.Error != "" {
		return parser.PgbenchOutput{}, fmt.Errorf("pgbench failed: %s", result.Result.Error)
	}
	if result.Result.StartedUnixNano <= 0 {
		return parser.PgbenchOutput{}, fmt.Errorf("load generator returned no measurement start")
	}
	startedAt := time.Unix(0, result.Result.StartedUnixNano).UTC()
	output := result.Result.Stderr + "\n" + result.Result.Stdout
	return parser.ParsePgbenchOutput(strings.NewReader(output), startedAt)
}

func saveResult(ctx context.Context, repository *storage.PostgresRepository, runID uuid.UUID, agent string, parsed parser.PgbenchOutput, err error, expected time.Duration) bool {
	return persistResult(ctx, repository.SaveResult, runID, agent, parsed, err, expected)
}

func persistResult(ctx context.Context, save func(context.Context, uuid.UUID, models.BenchmarkRunResult) error, runID uuid.UUID, agent string, parsed parser.PgbenchOutput, cause error, expected time.Duration) bool {
	if cause == nil {
		cause = parser.ValidateOutput(parsed, expected)
	}
	result := models.BenchmarkRunResult{
		Version: parsed.Version, FinishedAt: time.Now().UTC(), TotalTransactions: parsed.TotalTransactions,
		Summary: parsed.Summary, Samples: parsed.Samples,
	}
	if len(parsed.Samples) > 0 {
		startedAt := parsed.Samples[0].IntervalStart
		result.StartedAt = &startedAt
	}
	if cause != nil {
		message := cause.Error()
		result.ErrorMessage = &message
		fmt.Fprintf(os.Stderr, "run %s on %s failed: %v\n", runID, agent, cause)
	}
	if err := save(ctx, runID, result); err != nil {
		fmt.Fprintf(os.Stderr, "save run %s on %s failed: %v\n", runID, agent, err)
		return false
	}
	if cause != nil {
		return false
	}
	fmt.Printf("saved benchmark run %s on %s: %d samples\n", runID, agent, len(parsed.Samples))
	return true
}

func failRun(repository *storage.PostgresRepository, runID uuid.UUID, cause error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := repository.FailRun(ctx, runID, time.Now().UTC(), cause.Error()); err != nil {
		fmt.Fprintf(os.Stderr, "also failed to mark run %s as failed: %v\n", runID, err)
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
