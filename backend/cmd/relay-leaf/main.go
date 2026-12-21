package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/term"
	"relay-leaf/backend/internal/admin"
	"relay-leaf/backend/internal/database"
)

const usage = "Usage: relay-leaf serve [--listen ADDRESS] [--log-level LEVEL] [--log-format FORMAT] | relay-leaf admin status | relay-leaf admin init --username NAME | relay-leaf admin recover --username NAME [--enable] | relay-leaf policy check [--json] <FILE|-> | relay-leaf policy test <FILE|-> --window WINDOW [--input FILE|-] [--memory-enabled] | relay-leaf version"
const databaseTimeout = 30 * time.Second

var (
	buildVersion = "dev"
	buildCommit  = "none"
	buildDate    = "unknown"
)

var errPasswordCanceled = errors.New("password input canceled")

func main() {
	config := database.Config{
		Engine:      os.Getenv("RELAY_LEAF_DB_ENGINE"),
		SQLitePath:  os.Getenv("RELAY_LEAF_SQLITE_PATH"),
		PostgresURL: os.Getenv("RELAY_LEAF_POSTGRES_DSN"),
		CatalogDir:  os.Getenv("RELAY_LEAF_CATALOG_CACHE_DIR"),
	}
	readPassword := func() ([]byte, error) {
		fd := int(os.Stdin.Fd())
		if !term.IsTerminal(fd) {
			return readPasswordLine(os.Stdin)
		}
		return readTerminalPassword(fd, os.Stdin, os.Stderr)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := runWithInput(ctx, os.Args[1:], config, readPassword, os.Stdin, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func readTerminalPassword(fd int, input io.Reader, output io.Writer) ([]byte, error) {
	// Raw mode lets the terminal reader see Ctrl+C as input, return, and restore
	// the previous terminal mode before the command exits.
	state, err := term.MakeRaw(fd)
	if err != nil {
		return nil, errors.New("could not configure terminal for password input")
	}
	terminal := term.NewTerminal(struct {
		io.Reader
		io.Writer
	}{input, output}, "")
	password, readErr := terminal.ReadPassword("Administrator password: ")
	restoreErr := term.Restore(fd, state)
	if restoreErr != nil {
		return nil, errors.New("could not restore terminal after password input")
	}
	if errors.Is(readErr, io.EOF) {
		fmt.Fprintln(output)
		return nil, errPasswordCanceled
	}
	if readErr != nil && !errors.Is(readErr, term.ErrPasteIndicator) {
		fmt.Fprintln(output)
		return nil, errors.New("could not read password from terminal")
	}
	return []byte(password), nil
}

func run(ctx context.Context, args []string, config database.Config, readPassword func() ([]byte, error), stdout, stderr io.Writer) int {
	return runWithInput(ctx, args, config, readPassword, bytes.NewReader(nil), stdout, stderr)
}

func runWithInput(ctx context.Context, args []string, config database.Config, readPassword func() ([]byte, error), stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) != 0 && args[0] == "serve" {
		return runServe(ctx, args[1:], config, stdout, stderr)
	}
	if len(args) != 0 && args[0] == "policy" {
		return runPolicy(ctx, args[1:], stdin, stdout, stderr)
	}
	if len(args) != 0 && (args[0] == "version" || args[0] == "--version" || args[0] == "-v") {
		if len(args) != 1 {
			fmt.Fprintln(stderr, usage)
			return 2
		}
		if _, err := fmt.Fprintf(stdout, "relay-leaf %s (%s %s)\n", buildVersion, buildCommit, buildDate); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	}
	if len(args) < 2 || args[0] != "admin" {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	var err error
	switch {
	case args[1] == "status" && len(args) == 2:
		var state database.InitializationState
		state, err = status(ctx, config, database.ReadOnly)
		if err == nil {
			_, err = fmt.Fprintln(stdout, state)
		}
	case args[1] == "init":
		flags := flag.NewFlagSet("admin init", flag.ContinueOnError)
		flags.SetOutput(io.Discard)
		username := flags.String("username", "", "first administrator's username")
		if flags.Parse(args[2:]) != nil || flags.NArg() != 0 || *username == "" {
			fmt.Fprintln(stderr, usage)
			return 2
		}
		err = initialize(ctx, config, *username, readPassword)
		if err == nil {
			if _, err = fmt.Fprintln(stdout, database.Initialized); err != nil {
				err = errors.New("initialization committed; could not write result")
			}
		}
	case args[1] == "recover":
		flags := flag.NewFlagSet("admin recover", flag.ContinueOnError)
		flags.SetOutput(io.Discard)
		username := flags.String("username", "", "existing administrator's username")
		enable := flags.Bool("enable", false, "also enable the existing administrator")
		if flags.Parse(args[2:]) != nil || flags.NArg() != 0 || *username == "" {
			fmt.Fprintln(stderr, usage)
			return 2
		}
		err = recoverAdmin(ctx, config, *username, *enable, readPassword)
		if err == nil {
			_, err = fmt.Fprintln(stdout, "recovered")
		}
	default:
		fmt.Fprintln(stderr, usage)
		return 2
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		if errors.Is(err, errPasswordCanceled) {
			return 130
		}
		return 1
	}
	return 0
}

func recoverAdmin(ctx context.Context, config database.Config, username string, enable bool, readPassword func() ([]byte, error)) error {
	if err := admin.ValidateUsername(username); err != nil {
		return err
	}
	password, err := readPassword()
	defer clear(password)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, databaseTimeout)
	defer cancel()
	store, err := database.Open(ctx, config, database.ReadWrite)
	if err != nil {
		return err
	}
	defer store.Close()
	return store.RecoverAdmin(ctx, username, password, enable)
}

func status(ctx context.Context, config database.Config, mode database.OpenMode) (database.InitializationState, error) {
	ctx, cancel := context.WithTimeout(ctx, databaseTimeout)
	defer cancel()
	store, err := database.Open(ctx, config, mode)
	if err != nil {
		return "", err
	}
	defer store.Close()
	return store.InitializationStatus(ctx)
}

func initialize(ctx context.Context, config database.Config, username string, readPassword func() ([]byte, error)) error {
	if err := admin.ValidateUsername(username); err != nil {
		return err
	}
	// Allow SQLite to recover a hot journal on an existing file before inspection.
	state, err := status(ctx, config, database.ReadWrite)
	if err != nil && !errors.Is(err, database.ErrDatabaseMissing) {
		return err
	}
	if state == database.Initialized {
		return database.ErrAlreadyInitialized
	}
	password, err := readPassword()
	defer clear(password)
	if err != nil {
		return err
	}
	if err := admin.ValidatePassword(password); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, databaseTimeout)
	defer cancel()
	store, err := database.Open(ctx, config, database.ReadWriteCreate)
	if err != nil {
		return err
	}
	defer store.Close()
	return store.Initialize(ctx, username, password)
}

func readPasswordLine(in io.Reader) ([]byte, error) {
	reader := bufio.NewReaderSize(in, admin.MaxPasswordBytes+2)
	line, err := reader.ReadSlice('\n')
	defer clear(line)
	if errors.Is(err, bufio.ErrBufferFull) {
		return nil, errors.New("password line exceeds 1024 bytes")
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, errors.New("could not read password from standard input")
	}
	if err == nil {
		line = bytes.TrimSuffix(line, []byte("\n"))
		line = bytes.TrimSuffix(line, []byte("\r"))
	}
	return bytes.Clone(line), nil
}
