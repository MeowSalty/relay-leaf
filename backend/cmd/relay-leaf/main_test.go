package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"relay-leaf/backend/internal/database"
)

func TestAdminCommands(t *testing.T) {
	t.Chdir(t.TempDir())
	ctx := context.Background()
	const samplePassword = "password input for test"
	read := func() ([]byte, error) { return readPasswordLine(strings.NewReader(samplePassword + "\r\n")) }
	noPrompt := func() ([]byte, error) {
		t.Fatal("unexpected password read")
		return nil, nil
	}
	testRun := func(args []string, cfg database.Config, password func() ([]byte, error), wantCode int, wantOut string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		if code := run(ctx, args, cfg, password, &stdout, &stderr); code != wantCode || stdout.String() != wantOut {
			t.Fatalf("exit = %d, stdout = %q, stderr = %q", code, stdout.String(), stderr.String())
		}
		if strings.Contains(stdout.String()+stderr.String(), samplePassword) {
			t.Error("CLI echoed the password")
		}
	}
	cfg := database.Config{}
	statusArgs := []string{"admin", "status"}
	initArgs := []string{"admin", "init", "--username", "admin"}
	testRun(statusArgs, cfg, noPrompt, 1, "")
	testRun(initArgs, cfg, func() ([]byte, error) { return nil, errors.New("bad input") }, 1, "")
	testRun(initArgs, cfg, func() ([]byte, error) { return nil, errPasswordCanceled }, 130, "")
	if _, err := os.Stat(database.DefaultSQLitePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("database created unexpectedly: %v", err)
	}
	testRun([]string{"admin", "init", "--password=" + samplePassword}, cfg, noPrompt, 2, "")
	testRun(initArgs, cfg, read, 0, "initialized\n")
	testRun(statusArgs, cfg, noPrompt, 0, "initialized\n")
	testRun(initArgs, cfg, noPrompt, 1, "")

	// Add an unexpected column to relay_initialization to simulate an
	// incompatible database schema while preserving an initialized admin row.
	db, err := sql.Open("sqlite", "file:"+database.DefaultSQLitePath+"?mode=rw")
	if err != nil {
		t.Fatal(err)
	}
	_, alterErr := db.Exec("ALTER TABLE relay_initialization ADD COLUMN unexpected_column INTEGER NOT NULL DEFAULT 1")
	closeErr := db.Close()
	if err := errors.Join(alterErr, closeErr); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(database.DefaultSQLitePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{statusArgs, initArgs} {
		var out, errOut bytes.Buffer
		code := run(ctx, args, cfg, noPrompt, &out, &errOut)
		if code != 1 || out.Len() != 0 || errOut.String() != database.ErrIncompatibleSchema.Error()+"\n" {
			t.Fatalf("obsolete schema command %v = %d, stdout = %q, stderr = %q", args, code, out.String(), errOut.String())
		}
	}
	if after, err := os.ReadFile(database.DefaultSQLitePath); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("obsolete database file changed (read error = %v)", err)
	}

	corrupt := database.Config{SQLitePath: filepath.Join(t.TempDir(), "corrupt.db")}
	contents := []byte("not a SQLite database")
	if err := os.WriteFile(corrupt.SQLitePath, contents, 0600); err != nil {
		t.Fatal(err)
	}
	testRun(statusArgs, corrupt, noPrompt, 1, "")
	testRun(initArgs, corrupt, noPrompt, 1, "")
	if actual, err := os.ReadFile(corrupt.SQLitePath); err != nil || !bytes.Equal(actual, contents) {
		t.Fatal("unrecognized file changed")
	}
	badPostgres := database.Config{Engine: "postgres", PostgresURL: "postgres://x:" + samplePassword}
	testRun(initArgs, badPostgres, noPrompt, 1, "")
}

func TestReadPasswordLine(t *testing.T) {
	maximum := strings.Repeat("x", 1024)
	for _, suffix := range []string{"", "\n", "\r\n"} {
		got, err := readPasswordLine(strings.NewReader(maximum + suffix))
		if err != nil || string(got) != maximum {
			t.Fatalf("password read length = %d, error = %v", len(got), err)
		}
	}
	if _, err := readPasswordLine(strings.NewReader(maximum + "xx\n")); err == nil {
		t.Fatal("password reader accepted an overlong line")
	}
}

func TestConcurrentAdminInitOnMissingFile(t *testing.T) {
	cfg := database.Config{SQLitePath: filepath.Join(t.TempDir(), database.DefaultSQLitePath)}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	ready := make(chan struct{}, 2)
	release := make(chan struct{})
	type result struct {
		code   int
		stdout string
		stderr string
	}
	results := make(chan result, 2)
	for _, username := range []string{"first", "second"} {
		go func() {
			var stdout, stderr bytes.Buffer
			readPassword := func() ([]byte, error) {
				ready <- struct{}{}
				select {
				case <-release:
					return []byte("test password for " + username), nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			code := run(ctx, []string{"admin", "init", "--username", username}, cfg, readPassword, &stdout, &stderr)
			results <- result{code, stdout.String(), stderr.String()}
		}()
	}
	for range 2 {
		select {
		case <-ready:
		case result := <-results:
			t.Fatalf("command ended before both attempts observed the missing file: %+v", result)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	close(release)
	successes := 0
	for range 2 {
		result := <-results
		switch {
		case result.code == 0 && result.stdout == "initialized\n":
			successes++
		case result.code == 1 && result.stderr == database.ErrAlreadyInitialized.Error()+"\n":
		default:
			t.Fatalf("unexpected concurrent result: %+v", result)
		}
	}
	if successes != 1 {
		t.Fatalf("committed %d initializations; want 1", successes)
	}
}

func TestInitRecoversInterruptedSQLiteTransaction(t *testing.T) {
	t.Chdir(t.TempDir())
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.Command(exe, "-test.run=^TestLeaveSQLiteJournal$")
	child.Env = append(os.Environ(), "RELAY_LEAF_TEST_LEAVE_SQLITE_JOURNAL=1")
	output, err := child.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 42 {
		t.Fatalf("could not create interrupted SQLite transaction: %v: %s", err, output)
	}
	if _, err := os.Stat(database.DefaultSQLitePath + "-journal"); err != nil {
		t.Fatal("child did not leave a rollback journal")
	}
	ctx := context.Background()
	cfg := database.Config{}
	if _, err := status(ctx, cfg, database.ReadOnly); err == nil {
		t.Fatal("read-only status unexpectedly read the hot journal")
	}
	readPassword := func() ([]byte, error) { return []byte("test password"), nil }
	if err := initialize(ctx, cfg, "admin", readPassword); err != nil {
		t.Fatal(err)
	}
	if state, err := status(ctx, cfg, database.ReadOnly); err != nil || state != database.Initialized {
		t.Fatalf("initialization status = %q, %v", state, err)
	}
}

func TestLeaveSQLiteJournal(t *testing.T) {
	if os.Getenv("RELAY_LEAF_TEST_LEAVE_SQLITE_JOURNAL") != "1" {
		t.Skip("fixture subprocess")
	}
	file, err := os.OpenFile(database.DefaultSQLitePath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+database.DefaultSQLitePath+"?mode=rw&_pragma=cache_size(5)")
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		"VACUUM",
		"BEGIN IMMEDIATE",
		"CREATE TABLE interrupted (value BLOB)",
		"WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i + 1 FROM n WHERE i < 64) " +
			"INSERT INTO interrupted SELECT zeroblob(4096) FROM n",
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	// Leave the connection and transaction open for SQLite to recover.
	os.Exit(42)
}

func TestVersionCommand(t *testing.T) {
	origVersion, origCommit, origDate := buildVersion, buildCommit, buildDate
	defer func() {
		buildVersion, buildCommit, buildDate = origVersion, origCommit, origDate
	}()

	ctx := context.Background()
	cfg := database.Config{}
	noPrompt := func() ([]byte, error) {
		t.Fatal("unexpected password read")
		return nil, nil
	}

	for _, cmd := range []string{"version", "--version", "-v"} {
		var stdout, stderr bytes.Buffer
		code := run(ctx, []string{cmd}, cfg, noPrompt, &stdout, &stderr)
		want := "relay-leaf dev (none unknown)\n"
		if code != 0 || stdout.String() != want || stderr.Len() != 0 {
			t.Fatalf("%q: exit = %d, stdout = %q, stderr = %q; want exit 0, stdout %q", cmd, code, stdout.String(), stderr.String(), want)
		}
		fields := strings.Fields(stdout.String())
		if len(fields) < 2 || fields[1] != "dev" {
			t.Fatalf("%q: second field = %v; want %q", cmd, fields, "dev")
		}
	}

	for _, args := range [][]string{
		{"version", "extra"},
		{"--version", "extra"},
		{"-v", "extra"},
	} {
		var stdout, stderr bytes.Buffer
		code := run(ctx, args, cfg, noPrompt, &stdout, &stderr)
		if code != 2 || stdout.Len() != 0 || stderr.String() != usage+"\n" {
			t.Fatalf("%v: exit = %d, stdout = %q, stderr = %q; want exit 2 with usage", args, code, stdout.String(), stderr.String())
		}
	}

	buildVersion = "v1.2.3"
	buildCommit = "abc1234"
	buildDate = "2026-04-01T12:00:00Z"

	var stdout, stderr bytes.Buffer
	code := run(ctx, []string{"version"}, cfg, noPrompt, &stdout, &stderr)
	want := "relay-leaf v1.2.3 (abc1234 2026-04-01T12:00:00Z)\n"
	if code != 0 || stdout.String() != want || stderr.Len() != 0 {
		t.Fatalf("injected version: exit = %d, stdout = %q, stderr = %q; want exit 0, stdout %q", code, stdout.String(), stderr.String(), want)
	}
	fields := strings.Fields(stdout.String())
	if len(fields) < 2 || fields[1] != "v1.2.3" {
		t.Fatalf("injected version: second field = %v; want %q", fields, "v1.2.3")
	}
}
