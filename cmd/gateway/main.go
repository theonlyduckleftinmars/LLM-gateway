// Command gateway serves the LLM gateway HTTP API.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/theonlyduckleftinmars/LLM-gateway/internal/api"
	"github.com/theonlyduckleftinmars/LLM-gateway/internal/config"
	"github.com/theonlyduckleftinmars/LLM-gateway/internal/gateway"
	"github.com/theonlyduckleftinmars/LLM-gateway/internal/provider"
	"github.com/theonlyduckleftinmars/LLM-gateway/internal/store"
	"github.com/theonlyduckleftinmars/LLM-gateway/internal/telemetry"
)

const (
	redisTimeout  = 500 * time.Millisecond
	shutdownGrace = 12 * time.Second // request deadline 10 s plus 1 s of post-call writes
	telemetryWait = 5 * time.Second
)

// Fixed texts for failures whose underlying errors are not shown. config.LoadEnv and config.Load
// errors are: they name fields only, never values (their tests prove it).
var (
	errRedis    = errors.New("store_unavailable")
	errTelem    = errors.New("telemetry_setup_failed")
	errGateway  = errors.New("gateway_setup_failed")
	errListen   = errors.New("listen_failed")
	errServe    = errors.New("serve_failed")
	errProvider = errors.New("provider_setup_failed")
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Getenv, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		stop()
		os.Exit(1)
	}
}

func run(ctx context.Context, getenv func(string) string, stdout io.Writer) error {
	slog.SetDefault(slog.New(slog.NewJSONHandler(stdout, nil)))
	env, err := config.LoadEnv(getenv)
	if err != nil {
		return fmt.Errorf("invalid_environment: %w", err)
	}
	cfg, err := config.Load(env.ConfigPath, env, getenv)
	if err != nil {
		return fmt.Errorf("invalid_config: %w", err)
	}
	adapters, err := buildAdapters(cfg)
	if err != nil {
		return err
	}
	rdb, err := connect(ctx, env.RedisURL)
	if err != nil {
		return err
	}
	defer func() { _ = rdb.Close() }()
	tel, err := telemetry.Setup(ctx, getenv)
	if err != nil {
		return errTelem
	}
	st := store.New(rdb, "gw:", time.Now)
	g, err := gateway.New(cfg, adapters, st, tel, gateway.Deadline)
	if err != nil {
		return errGateway
	}
	ln, err := net.Listen("tcp", "[::]:"+env.Port)
	if err != nil {
		return errListen
	}
	srv := &http.Server{
		Handler:           api.NewHandler(g, env.GatewayToken, st.Ping, slog.Default()),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second,
	}
	if getenv("OTEL_EXPORTER_OTLP_ENDPOINT") == "" {
		slog.Info("telemetry_off")
	}
	slog.Info("listening", "port", env.Port)
	return serve(ctx, srv, ln, tel)
}

func buildAdapters(cfg *config.Config) (map[string]provider.Adapter, error) {
	client := provider.NewClient()
	out := make(map[string]provider.Adapter, len(cfg.Targets))
	for id, tg := range cfg.Targets {
		ad, err := provider.New(tg, client)
		if err != nil {
			return nil, errProvider
		}
		out[id] = ad
	}
	return out, nil
}

// connect builds the client with short timeouts so a dead Valkey answers 503 quickly, and pings it.
func connect(ctx context.Context, url string) (*redis.Client, error) {
	opts, err := redis.ParseURL(url)
	if err != nil {
		return nil, errRedis
	}
	opts.DialTimeout, opts.ReadTimeout, opts.WriteTimeout, opts.MaxRetries = redisTimeout, redisTimeout, redisTimeout, 1
	opts.ContextTimeoutEnabled = true // context deadlines (the /healthz bound, the request deadline) reach Redis
	rdb := redis.NewClient(opts)
	if rdb.Ping(ctx).Err() != nil {
		_ = rdb.Close()
		return nil, errRedis
	}
	return rdb, nil
}

// serve runs srv until ctx is done, then drains it and flushes telemetry, each under its own bound.
func serve(ctx context.Context, srv *http.Server, ln net.Listener, tel *telemetry.Telemetry) error {
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	var result error
	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			result = errServe
		}
	case <-ctx.Done():
		sctx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
		if srv.Shutdown(sctx) != nil {
			result = errServe
		}
		cancel()
	}
	tctx, cancel := context.WithTimeout(context.Background(), telemetryWait)
	defer cancel()
	_ = tel.Shutdown(tctx) // fixed-text error; a failed flush must not change the exit status
	return result
}
