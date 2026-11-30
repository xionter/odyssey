package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestWorkerE2E(t *testing.T) {
	odyssey := os.Getenv("ODYSSEY_BIN")
	if odyssey == "" {
		t.Skip("set ODYSSEY_BIN to run the end-to-end test")
	}
	if os.Geteuid() == 0 {
		t.Fatal("initdb requires a non-root user")
	}
	pgBin := os.Getenv("PG_BIN")
	if pgBin == "" {
		output, err := exec.Command("pg_config", "--bindir").Output()
		if err != nil {
			t.Fatal("set PG_BIN or install pg_config")
		}
		pgBin = strings.TrimSpace(string(output))
	}
	dir := t.TempDir()
	env := []string{}
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if !strings.HasPrefix(key, "PG") && !strings.HasPrefix(key, "LC_") && key != "LANG" && key != "PATH" {
			env = append(env, entry)
		}
	}
	env = append(env, "PATH="+pgBin+string(os.PathListSeparator)+os.Getenv("PATH"), "LC_ALL=C")
	run := func(binary string, args ...string) {
		t.Helper()
		output, err := runCommand(env, binary, args...)
		if err != nil {
			t.Fatalf("%s: %v\n%s", binary, err, output)
		}
	}
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	worker := filepath.Join(dir, "worker")
	server := filepath.Join(dir, "server")
	run("go", "build", "-o", worker, ".")
	run("go", "build", "-o", server, "./cmd/load-generator-server")

	pgPort := freePort(t)
	data := filepath.Join(dir, "data")
	run(filepath.Join(pgBin, "initdb"), "-D", data, "-U", "postgres", "--auth=trust", "--no-locale", "--encoding=UTF8")
	pgConfig := fmt.Sprintf("listen_addresses = '127.0.0.1'\nport = %d\nunix_socket_directories = ''\nshared_buffers = '16MB'\n", pgPort)
	pgPath := filepath.Join(data, "postgresql.conf")
	write(pgPath, pgConfig)
	startProcess(t, env, filepath.Join(dir, "postgres.log"), filepath.Join(pgBin, "postgres"), "-D", data)

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	url := func(database string) string {
		return fmt.Sprintf("postgres://postgres@127.0.0.1:%d/%s?sslmode=disable&connect_timeout=2", pgPort, database)
	}
	var db *pgx.Conn
	waitReady(t, func(ctx context.Context) error {
		var err error
		db, err = pgx.Connect(ctx, url("postgres"))
		return err
	})
	defer closeDB(db)
	for _, name := range []string{"backend", "empty_backend", "results"} {
		if _, err := db.Exec(ctx, "CREATE DATABASE "+name); err != nil {
			t.Fatal(err)
		}
	}
	results, err := pgx.Connect(ctx, url("results"))
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB(results)
	files, err := filepath.Glob("migrations/*.sql")
	if err != nil || len(files) == 0 {
		t.Fatalf("find migrations: %v", err)
	}
	for _, path := range files {
		sql, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := results.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
	run(filepath.Join(pgBin, "pgbench"), "-i", "-s", "1", "-h", "127.0.0.1", "-p", strconv.Itoa(pgPort), "-U", "postgres", "backend")
	var exists bool
	if err := db.QueryRow(ctx, "SELECT EXISTS (SELECT FROM pg_database WHERE datname = 'workload')").Scan(&exists); err != nil || exists {
		t.Fatalf("workload must exist only as an Odyssey alias: exists=%v, error=%v", exists, err)
	}

	odysseyPort := freePort(t)
	odysseyConfig := fmt.Sprintf(`daemonize no
log_to_stdout yes
log_format "%%p %%t %%l %%m\n"
workers 1
resolvers 1
locks_dir %q
listen {
 host "127.0.0.1"
 port %d
}
storage "backend" {
 type "remote"
 host "127.0.0.1"
 port %d
}
`, dir, odysseyPort, pgPort)
	for _, route := range []struct{ alias, database string }{{"workload", "backend"}, {"unprepared", "empty_backend"}} {
		odysseyConfig += fmt.Sprintf(`database %q {
 user "postgres" {
  authentication "none"
  storage "backend"
  storage_db %q
  storage_user "postgres"
  pool "transaction"
  pool_size 4
 }
}
`, route.alias, route.database)
	}
	odysseyPath := filepath.Join(dir, "odyssey.conf")
	write(odysseyPath, odysseyConfig)
	startProcess(t, env, filepath.Join(dir, "odyssey.log"), odyssey, odysseyPath)
	waitReady(t, func(ctx context.Context) error {
		conn, err := pgx.Connect(ctx, fmt.Sprintf("postgres://postgres@127.0.0.1:%d/workload?sslmode=disable", odysseyPort))
		if err != nil {
			return err
		}
		defer closeDB(conn)
		return conn.Ping(ctx)
	})
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(freePort(t)))
	startProcess(t, env, filepath.Join(dir, "server.log"), server, "-address", address)
	waitReady(t, func(ctx context.Context) error {
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
		if err == nil {
			conn.Close()
		}
		return err
	})

	for _, test := range []struct{ name, database, status string }{{"success", "workload", "succeeded"}, {"error", "unprepared", "failed"}} {
		t.Run(test.name, func(t *testing.T) {
			output, err := runCommand(env, worker,
				"-database-url", url("results"), "-agent", address,
				"-host", "127.0.0.1", "-port", strconv.Itoa(odysseyPort),
				"-db", test.database, "-user", "postgres", "-clients", "1", "-duration", "3", "-progress", "1",
				"-commit-hash", "e2e", "-environment", test.name,
				"-odyssey-config", odysseyPath, "-postgres-config", pgPath)
			if (err == nil) != (test.status == "succeeded") {
				t.Fatalf("worker: %v\n%s", err, output)
			}
			var id, status, commit, config, hash string
			var version, message *string
			var total *int64
			var valid bool
			err = results.QueryRow(ctx, `SELECT id::text, status, commit_hash, odyssey_config, odyssey_config_sha256,
 pgbench_version, error_message, total_transactions,
 postgres_config = $2 AND postgres_config_sha256 = $3
 AND finished_at >= started_at AND pgbench_args->>'db' = $4
 FROM benchmark_runs WHERE environment_id = $1`, test.name, pgConfig, fmt.Sprintf("%x", sha256.Sum256([]byte(pgConfig))), test.database).Scan(
				&id, &status, &commit, &config, &hash, &version, &message, &total, &valid)
			if err != nil {
				t.Fatal(err)
			}
			if status != test.status || commit != "e2e" || config != odysseyConfig || hash != fmt.Sprintf("%x", sha256.Sum256([]byte(odysseyConfig))) || !valid {
				t.Fatalf("invalid run: status=%s commit=%s valid=%v", status, commit, valid)
			}
			var samples, failed int64
			if err := results.QueryRow(ctx, `SELECT count(*), COALESCE(sum(failed_transactions), 0)
 FROM benchmark_samples WHERE run_id = $1`, id).Scan(&samples, &failed); err != nil {
				t.Fatal(err)
			}
			if test.status == "failed" {
				if message == nil || !strings.Contains(*message, "pgbench exited with code") || samples != 0 {
					t.Fatalf("invalid failure: error=%v samples=%d", message, samples)
				}
				return
			}
			if version == nil || *version == "" || total == nil || *total <= 0 || message != nil || samples == 0 || failed != 0 {
				t.Fatalf("invalid result: version=%v total=%v error=%v samples=%d failed=%d", version, total, message, samples, failed)
			}
			backend, err := pgx.Connect(ctx, url("backend"))
			if err != nil {
				t.Fatal(err)
			}
			defer closeDB(backend)
			var transactions int64
			if err := backend.QueryRow(ctx, "SELECT count(*) FROM pgbench_history").Scan(&transactions); err != nil {
				t.Fatal(err)
			}
			if transactions != *total {
				t.Fatalf("backend transactions=%d, saved total=%d", transactions, *total)
			}
		})
	}
}

func runCommand(env []string, binary string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = env
	cmd.WaitDelay = 2 * time.Second
	output, err := cmd.CombinedOutput()
	return string(output), err
}

func startProcess(t *testing.T, env []string, path, binary string, args ...string) {
	t.Helper()
	log, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary, args...)
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		log.Close()
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		defer log.Close()
		syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Errorf("%s did not stop", binary)
		}
		if t.Failed() {
			text, _ := os.ReadFile(path)
			t.Logf("%s:\n%s", binary, text)
		}
	})
}

func freePort(t *testing.T) int {
	t.Helper()
	conn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	return conn.Addr().(*net.TCPAddr).Port
}

func waitReady(t *testing.T, check func(context.Context) error) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	var err error
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		err = check(ctx)
		cancel()
		if err == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("server not ready: %v", err)
}

func closeDB(conn *pgx.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	conn.Close(ctx)
}
