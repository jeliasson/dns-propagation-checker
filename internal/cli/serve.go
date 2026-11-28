package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jeliasson/dns-propagation-checker/internal/resolve"
	"github.com/jeliasson/dns-propagation-checker/internal/server"
)

func runServe(args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)

	addr := fs.String("addr", envOr("DNSPC_ADDR", ":3000"), "listen address")
	rateBurst := fs.Int("rate-burst", 20, "requests allowed per rate window, per client")
	queryBudget := fs.Int("query-budget", server.DefaultQueryBudget,
		"DNS queries (servers x records) allowed per rate window, per client")
	rateWindow := fs.Duration("rate-window", time.Minute, "rate limit window")
	timeout := fs.Duration("timeout", resolve.DefaultTimeout, "per-query DNS timeout")
	clientIPHeader := fs.String("client-ip-header", os.Getenv("DNSPC_CLIENT_IP_HEADER"),
		"take the client IP from this header, e.g. CF-Connecting-IP (only if every request comes through the proxy that sets it)")
	defaultHops, err := envInt("DNSPC_TRUSTED_HOPS", 0)
	if err != nil {
		return err
	}
	trustedHops := fs.Int("trusted-hops", defaultHops,
		"number of trusted proxies appending to X-Forwarded-For; the client is that many entries from the right")
	logLevel := fs.String("log-level", envOr("DNSPC_LOG_LEVEL", "info"), "debug, info, warn or error")

	fs.Usage = func() {
		fmt.Fprint(stderr, "Usage: dnspc serve [flags]\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *trustedHops < 0 {
		return fmt.Errorf("invalid -trusted-hops %d: must be 0 or more", *trustedHops)
	}

	level, err := parseLevel(*logLevel)
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: level}))
	if os.Getenv("DNSPC_TRUST_PROXY") != "" {
		logger.Warn("DNSPC_TRUST_PROXY has been removed and is ignored; " +
			"set DNSPC_CLIENT_IP_HEADER or DNSPC_TRUSTED_HOPS instead")
	}

	app := server.New(server.Config{
		RateBurst:    *rateBurst,
		RateWindow:   *rateWindow,
		QueryBudget:  *queryBudget,
		QueryTimeout: *timeout,
		Logger:       logger,

		ClientIPHeader: strings.TrimSpace(*clientIPHeader),
		TrustedHops:    *trustedHops,
	})
	defer app.Close()

	httpServer := &http.Server{
		Addr:              *addr,
		Handler:           app,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
		// Long enough for the slowest query plus its own timeout margin.
		WriteTimeout: *timeout + 30*time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errs := make(chan error, 1)
	go func() {
		logger.Info("listening", "addr", *addr, "version", Version,
			"client_ip_header", *clientIPHeader, "trusted_hops", *trustedHops)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errs <- err
		}
		close(errs)
	}()

	select {
	case err := <-errs:
		return err
	case <-ctx.Done():
		logger.Info("shutting down")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return httpServer.Shutdown(shutdownCtx)
}

func parseLevel(name string) (slog.Level, error) {
	var level slog.Level
	if err := level.UnmarshalText([]byte(name)); err != nil {
		return 0, fmt.Errorf("invalid log level %q", name)
	}
	return level, nil
}

// envInt reads an integer from the environment, or fallback if unset.
func envInt(key string, fallback int) (int, error) {
	value := os.Getenv(key)
	if value == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil {
		return 0, fmt.Errorf("invalid %s %q: must be a number", key, value)
	}
	return n, nil
}

func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
