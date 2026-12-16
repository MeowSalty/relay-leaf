package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"relay-leaf/backend/internal/adminweb"
	"relay-leaf/backend/internal/database"
	"relay-leaf/backend/internal/gateway"
	"relay-leaf/backend/internal/logging"
	"relay-leaf/backend/internal/management"
	"strconv"
	"sync"
	"time"
)

func runServe(ctx context.Context, args []string, config database.Config, stdout, stderr io.Writer) int {
	defaultListen := os.Getenv("RELAY_LEAF_LISTEN")
	if defaultListen == "" {
		defaultListen = "127.0.0.1:8080"
	}
	defaultLogLevel := os.Getenv("RELAY_LEAF_LOG_LEVEL")
	defaultLogFormat := os.Getenv("RELAY_LEAF_LOG_FORMAT")
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	flags.SetOutput(stderr)
	address := flags.String("listen", defaultListen, "HTTP listening address")
	logLevel := flags.String("log-level", defaultLogLevel, "log level: debug, info, warn, error")
	logFormat := flags.String("log-format", defaultLogFormat, "log format: text, json")
	if flags.Parse(args) != nil || flags.NArg() != 0 {
		return 2
	}
	logCfg, err := logging.ParseConfig(*logLevel, *logFormat, os.Getenv("RELAY_LEAF_LOG_SOURCE"))
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	logger := logging.New(logCfg, stderr)
	if err := serve(ctx, config, *address, stdout, logger); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

func serve(ctx context.Context, config database.Config, address string, output io.Writer, logger *slog.Logger) error {
	logger = logging.Ensure(logger)
	serverLog := logger.With("component", "server")
	engine := config.Engine
	if engine == "" {
		engine = "sqlite"
	}
	serverLog.Info("server.starting", "listen", address, "db_engine", engine)

	startup, cancelStartup := context.WithTimeout(ctx, databaseTimeout)
	defer cancelStartup()
	store, err := database.Open(startup, config, database.ReadWriteCreate)
	if err != nil {
		serverLog.Error("server.db_open_failed", "db_engine", engine, "err", logging.SanitizeError(err))
		return err
	}
	defer store.Close()
	serverLog.Info("server.db_opened", "db_engine", engine, "db_target", sanitizedDBTarget(config))

	if err := configureObservationRetention(startup, store); err != nil {
		serverLog.Error("server.observation_retention_failed", "err", err.Error())
		return err
	}
	runtime := gateway.NewRuntime(store)
	runtime.SetLogger(logger)
	if err := runtime.Refresh(startup); err != nil {
		serverLog.Error("server.initial_refresh_failed", "err", logging.SanitizeError(err))
		return err
	}
	serverLog.Info("server.initial_refresh_completed")
	if _, err := store.Catalog(startup); err != nil {
		serverLog.Warn("catalog.load_failed", "source", "models_dev", "err", logging.SanitizeError(err))
	}

	listener, err := net.Listen("tcp", address)
	if err != nil {
		serverLog.Error("server.listen_failed", "listen", address, "err", err.Error())
		return fmt.Errorf("bind HTTP listener: %w", err)
	}
	defer listener.Close()

	watch, stopWatch := context.WithCancel(ctx)
	var background sync.WaitGroup
	background.Add(1)
	go func() {
		defer background.Done()
		runtime.Watch(watch)
	}()
	var stopOnce sync.Once
	waitBackground := func() {
		stopOnce.Do(func() {
			stopWatch()
			stopped := make(chan struct{})
			go func() {
				background.Wait()
				close(stopped)
			}()
			select {
			case <-stopped:
			case <-time.After(5 * time.Second):
				serverLog.Warn("server.background_stop_timeout")
			}
		})
	}
	defer waitBackground()

	mgmt := management.New(store, runtime)
	mgmt.SetLogger(logger)
	server := &http.Server{
		Handler:           newServerHandler(logger, mgmt, runtime),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       90 * time.Second,
		ErrorLog:          slog.NewLogLogger(logger.With("component", "http_server").Handler(), slog.LevelWarn),
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	serverLog.Info("server.started", "listen_addr", listener.Addr().String())
	fmt.Fprintln(output, "Listening on", listener.Addr().String())
	select {
	case err := <-done:
		if !errors.Is(err, http.ErrServerClosed) {
			serverLog.Error("server.serve_failed", "err", err.Error())
			return err
		}
	case <-ctx.Done():
		serverLog.Info("server.shutdown_starting")
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			serverLog.Warn("server.shutdown_forced", "err", err.Error())
			_ = server.Close()
		}
		<-done
	}
	waitBackground()
	serverLog.Info("server.stopped")
	return nil
}

func newServerHandler(logger *slog.Logger, mgmt http.Handler, runtime *gateway.Runtime) http.Handler {
	mux := http.NewServeMux()
	mux.Handle(management.Prefix+"/", logging.HTTPMiddleware(logger, "management", mgmt))
	mux.Handle("/admin/", logging.HTTPMiddleware(logger, "adminweb", adminweb.Handler()))
	gatewayHandler := logging.HTTPMiddleware(logger, "gateway", runtime)
	mux.HandleFunc("/", func(w http.ResponseWriter, req *http.Request) {
		if !gateway.IsDataPlanePath(req.URL.EscapedPath()) {
			http.NotFound(w, req)
			return
		}
		gatewayHandler.ServeHTTP(w, req)
	})
	return mux
}

func sanitizedDBTarget(config database.Config) string {
	if config.Engine == "postgres" {
		return logging.SanitizeURL(config.PostgresURL)
	}
	if config.SQLitePath != "" {
		return config.SQLitePath
	}
	return database.DefaultSQLitePath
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
