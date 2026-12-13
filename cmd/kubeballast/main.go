// Command kubeballast finds over-provisioned and idle workloads in a
// Kubernetes cluster and recommends right-sized resources.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/pfurpass/kubeballast/internal/analyzer"
	"github.com/pfurpass/kubeballast/internal/api"
	"github.com/pfurpass/kubeballast/internal/collector"
	"github.com/pfurpass/kubeballast/internal/config"
	"github.com/pfurpass/kubeballast/internal/store"
	"github.com/pfurpass/kubeballast/internal/web"
)

// version is set at build time via -ldflags "-X main.version=...".
var version = "dev"

func main() {
	cfg, err := config.Load(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "kubeballast: invalid configuration:", err)
		os.Exit(2)
	}

	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	log.Info("kubeballast starting",
		"version", version,
		"listen", cfg.ListenAddr,
		"mock", cfg.Mock,
		"scrapeInterval", cfg.ScrapeInterval.String(),
		"retention", cfg.Retention.String(),
		"historyCapacity", cfg.HistoryCapacity(),
		"excludedNamespaces", cfg.ExcludedNamespaces,
	)

	if err := run(cfg, log); err != nil {
		log.Error("kubeballast stopped", "err", err)
		os.Exit(1)
	}
}

func run(cfg config.Config, log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var src collector.Source
	if cfg.Mock {
		src = collector.NewMockSource()
	} else {
		restCfg, err := collector.RESTConfig(cfg.Kubeconfig)
		if err != nil {
			return err
		}
		log.Info("connecting to cluster", "host", restCfg.Host)
		if src, err = collector.NewKubeSource(restCfg); err != nil {
			return err
		}
	}

	st := store.New(cfg.HistoryCapacity(), cfg.Retention)
	runner := collector.NewRunner(src, st, cfg.ScrapeInterval, cfg.Retention, cfg.IsExcluded, log)
	an := analyzer.New(st, analyzer.Settings{
		Pricing:    cfg.Pricing,
		Thresholds: cfg.Thresholds,
		Interval:   cfg.ScrapeInterval,
		Mock:       cfg.Mock,
	})
	ui, err := web.New(an, log)
	if err != nil {
		return fmt.Errorf("load dashboard templates: %w", err)
	}

	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           api.NewServer(st, an, runner.Ready, ui).Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	srvErr := make(chan error, 1)
	go func() {
		log.Info("http server listening", "addr", cfg.ListenAddr)
		if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			srvErr <- err
		}
		close(srvErr)
	}()

	go func() { _ = runner.Run(ctx) }()

	select {
	case err := <-srvErr:
		return fmt.Errorf("http server: %w", err)
	case <-ctx.Done():
	}
	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}
