package main

import (
	"context"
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
	inputPath := flag.String("input", "", "pgbench output file for local file mode")
	databaseURL := flag.String("database-url", os.Getenv("RESULTS_DATABASE_URL"), "results database URL")
	scenario := flag.String("scenario", "pgbench", "benchmark scenario name")
	environment := flag.String("environment", "", "benchmark environment identifier")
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
	run, err := readRun(*commitHash, *environment, *odysseyConfig, *postgresConfig)
	if err != nil {
		fatal(err)
	}
	if *scenario != "pgbench" {
		fatal(fmt.Errorf("only pgbench is supported"))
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
	run.Status = "running"
	run.PgbenchArgs = map[string]any{
		"clients": *clients, "duration": *duration, "progress": *progress,
		"host": *host, "port": *port, "db": *db, "user": *user,
		"warmup_seconds": 0, "protocol": "simple", "workload": "tpcb-like",
	}
	expected := time.Duration(*duration) * time.Second

	if *agentList == "" {
		runID := createRun(ctx, repository, run, "file")
		parsed, err := parser.ParsePgbenchOutputFile(*inputPath, fileStart)
		if !saveResult(ctx, repository, runID, "file", parsed, err, expected) {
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
	for i, address := range agents {
		generators[i].RunID = createRun(context.Background(), repository, run, address).String()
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
	ok := runErr == nil
	for i, generator := range generators {
		runID := uuid.MustParse(generator.RunID)
		if results == nil {
			failRun(repository, runID, runErr)
			continue
		}
		parsed, err := parseResult(results[i])
		if !saveResult(saveCtx, repository, runID, generator.Address, parsed, err, expected) {
			ok = false
		}
	}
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

func createRun(ctx context.Context, repository *storage.PostgresRepository, run models.BenchmarkRun, agent string) uuid.UUID {
	startedAt := time.Now().UTC()
	run.ID = uuid.New()
	run.AgentAddress = agent
	run.StartedAt = &startedAt
	if err := repository.CreateRun(ctx, run); err != nil {
		fatal(err)
	}
	return run.ID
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
	if err == nil {
		err = repository.SaveRunInfo(ctx, runID, parsed.Version, parsed.Samples[0].IntervalStart, parsed.TotalTransactions)
	}
	if err == nil {
		err = repository.SaveSamples(ctx, runID, parsed.Samples)
	}
	if err == nil {
		err = parser.ValidateOutput(parsed, expected)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "run %s on %s failed: %v\n", runID, agent, err)
		failRun(repository, runID, err)
		return false
	}
	if err := repository.CompleteRun(ctx, runID, time.Now().UTC()); err != nil {
		fmt.Fprintf(os.Stderr, "run %s on %s: %v\n", runID, agent, err)
		return false
	}
	fmt.Printf("saved benchmark run %s on %s: %d samples\n", runID, agent, len(parsed.Samples))
	return true
}

func failRun(repository *storage.PostgresRepository, runID uuid.UUID, cause error) {
	if err := repository.FailRun(context.Background(), runID, time.Now().UTC(), cause.Error()); err != nil {
		fmt.Fprintf(os.Stderr, "also failed to mark run %s as failed: %v\n", runID, err)
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
