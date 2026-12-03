package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"relay-leaf/backend/internal/adminweb"
	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
	"relay-leaf/backend/internal/management"
	"strconv"
	"time"
)

func runServe(ctx context.Context, args []string, config database.Config, stdout, stderr io.Writer) int {
	defaultListen := os.Getenv("RELAY_LEAF_LISTEN")
	if defaultListen == "" {
		defaultListen = "127.0.0.1:8080"
	}
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	flags.SetOutput(stderr)
	address := flags.String("listen", defaultListen, "HTTP listening address")
	if flags.Parse(args) != nil || flags.NArg() != 0 {
		return 2
	}
	if err := serve(ctx, config, *address, stdout); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

func serve(ctx context.Context, config database.Config, address string, output io.Writer) error {
	startup, cancelStartup := context.WithTimeout(ctx, databaseTimeout)
	defer cancelStartup()
	store, err := database.Open(startup, config, database.ReadWriteCreate)
	if err != nil {
		return err
	}
	defer store.Close()
	if err := configureObservationRetention(startup, store); err != nil {
		return err
	}
	runtime := gateway.NewRuntime(store)
	if err := runtime.Refresh(startup); err != nil {
		return err
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return fmt.Errorf("bind HTTP listener: %w", err)
	}
	defer listener.Close()
	watch, stopWatch := context.WithCancel(ctx)
	defer stopWatch()
	go runtime.Watch(watch)
	mux := http.NewServeMux()
	mux.Handle(management.Prefix+"/", management.New(store, runtime))
	mux.Handle("/admin/", adminweb.Handler())
	mux.Handle("/", runtime)
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	fmt.Fprintln(output, "Listening on", listener.Addr().String())
	select {
	case err := <-done:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			_ = server.Close()
		}
		<-done
	}
	return nil
}

func configureObservationRetention(ctx context.Context, store *database.Store) error {
	var policy database.ObservationRetentionPolicy
	for name, value := range map[string]*time.Duration{"RELAY_LEAF_OBSERVATION_TTL": &policy.Main, "RELAY_LEAF_DIAGNOSTIC_TTL": &policy.Text} {
		if raw := os.Getenv(name); raw != "" {
			parsed, err := time.ParseDuration(raw)
			if err != nil || parsed < time.Second {
				return fmt.Errorf("invalid duration in %s", name)
			}
			*value = parsed
		}
	}
	if raw := os.Getenv("RELAY_LEAF_OBSERVATION_MAX_GROUPS"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 {
			return errors.New("invalid RELAY_LEAF_OBSERVATION_MAX_GROUPS")
		}
		policy.MaxGroups = parsed
	}
	state, err := store.InitializationStatus(ctx)
	if err != nil || state != database.Initialized {
		return err
	}
	return store.ConfigureObservationRetention(ctx, policy, time.Now())
}
