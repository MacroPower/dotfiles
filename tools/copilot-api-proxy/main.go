package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"go.jacobcolvin.com/dotfiles/tools/copilot-api-proxy/auth"
)

func main() {
	args := os.Args[1:]

	var cmd string

	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}

	var err error

	switch cmd {
	case "login":
		err = runLogin()
	case "serve":
		err = runServe(args)
	case "run":
		var code int

		code, err = runWrap(args)
		if err == nil {
			os.Exit(code)
		}

	case "", "-h", "-help", "--help":
		usage()

		return

	default:
		fmt.Fprintf(os.Stderr, "copilot-api-proxy: unknown command %q\n\n", cmd)
		usage()
		os.Exit(2)
	}

	if err != nil {
		fmt.Fprintln(os.Stderr, "copilot-api-proxy:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `copilot-api-proxy serves the Anthropic Messages API from a GitHub Copilot subscription.

Usage:
  copilot-api-proxy login            Authenticate with GitHub via the device flow.
  copilot-api-proxy run [args...]    Launch claude through a per-instance proxy; args pass to claude.
  copilot-api-proxy serve [--addr]   Run a standalone shared proxy.
`)
}

// runServe runs a standalone, long-lived proxy on a fixed address.
func runServe(args []string) error {
	cfg := Load()

	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.StringVar(&cfg.ListenAddr, "addr", cfg.ListenAddr, "listen address")

	err := fs.Parse(args)
	if err != nil {
		return fmt.Errorf("parse flags: %w", err)
	}

	err = requireLoopbackOrKey(cfg)
	if err != nil {
		return err
	}

	logger, closeLog, err := newLogger(cfg, true)
	if err != nil {
		return err
	}
	defer closeLog()

	managerOpts, err := managerOptions(cfg, logger)
	if err != nil {
		return err
	}

	mgr, err := auth.NewManager(managerOpts...)
	if err != nil {
		return fmt.Errorf("create token manager: %w", err)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	err = mgr.Start(ctx)
	if err != nil {
		if errors.Is(err, auth.ErrNoGitHubToken) {
			return fmt.Errorf("%w; run `copilot-api-proxy login`", auth.ErrNoGitHubToken)
		}

		return fmt.Errorf("start token manager: %w", err)
	}

	srv := NewServer(mgr, cfg, logger)
	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 30 * time.Second,
	}

	go func() {
		<-ctx.Done()

		shutCtx, shutCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer shutCancel()

		shutErr := httpSrv.Shutdown(shutCtx)
		if shutErr != nil {
			logger.WarnContext(ctx, "shutting down server", slog.Any("error", shutErr))
		}
	}()

	logger.InfoContext(ctx, "listening", slog.String("addr", cfg.ListenAddr))

	err = httpSrv.ListenAndServe()
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve: %w", err)
	}

	return nil
}

func runLogin() error {
	cfg := Load()

	dir := cfg.DataDir
	if dir == "" {
		d, err := auth.DefaultDataDir()
		if err != nil {
			return fmt.Errorf("resolve data directory: %w", err)
		}

		dir = d
	}

	logger, closeLog, err := newLogger(cfg, true)
	if err != nil {
		return err
	}
	defer closeLog()

	opts := []auth.Option{auth.WithLogger(logger)}
	if cfg.DataDir != "" {
		opts = append(opts, auth.WithDataDir(cfg.DataDir))
	}

	if ep, ok := cfg.ResolveEndpoints(); ok {
		opts = append(opts, auth.WithEndpoints(ep))
	}

	tok, err := auth.Login(context.Background(), os.Stdout, opts...)
	if err != nil {
		return fmt.Errorf("log in: %w", err)
	}

	err = auth.SaveGitHubToken(dir, tok)
	if err != nil {
		return fmt.Errorf("save github token: %w", err)
	}

	fmt.Println("Authenticated. Token saved to", dir)

	return nil
}

// requireLoopbackOrKey refuses to serve on a non-loopback address without a
// master key, so an unauthenticated proxy is never exposed beyond localhost.
func requireLoopbackOrKey(cfg Config) error {
	if cfg.MasterKey != "" {
		return nil
	}

	host, _, err := net.SplitHostPort(cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("parse listen address %q: %w", cfg.ListenAddr, err)
	}

	if strings.EqualFold(host, "localhost") {
		return nil
	}

	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return nil
	}

	return fmt.Errorf(
		"refusing to bind %s without a master key; set COPILOT_PROXY_MASTER_KEY or bind a loopback address",
		cfg.ListenAddr,
	)
}

func managerOptions(cfg Config, logger *slog.Logger) ([]auth.Option, error) {
	opts := []auth.Option{auth.WithEditorHeaders(cfg.Editor), auth.WithLogger(logger)}
	if cfg.DataDir != "" {
		opts = append(opts, auth.WithDataDir(cfg.DataDir))
	}

	if cfg.CopilotToken != "" {
		opts = append(opts, auth.WithGitHubToken(cfg.CopilotToken))
	}

	if cfg.GitHubToken != "" {
		opts = append(opts, auth.WithFallbackGitHubToken(cfg.GitHubToken))
	}

	if cfg.APIBase != "" {
		opts = append(opts, auth.WithAPIBaseOverride(cfg.APIBase))
	}

	accountBase, err := cfg.AccountTypeBaseURL()
	if err != nil {
		return nil, err
	}

	if accountBase != "" {
		opts = append(opts, auth.WithAccountTypeBase(accountBase))
	}

	if ep, ok := cfg.ResolveEndpoints(); ok {
		opts = append(opts, auth.WithEndpoints(ep))
	}

	return opts, nil
}
