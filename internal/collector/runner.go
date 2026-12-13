// Package collector gathers container specs and live usage, either from a
// cluster (KubeSource) or synthetically (MockSource), and feeds the store.
package collector

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/pfurpass/kubeballast/internal/model"
	"github.com/pfurpass/kubeballast/internal/store"
)

// Source produces one snapshot of the cluster.
type Source interface {
	Scan(ctx context.Context) (model.ScanResult, error)
}

// Backfiller is implemented by sources that can fabricate past scans
// (the mock), so the store starts with a full history window.
type Backfiller interface {
	Backfill(end time.Time, span, step time.Duration, emit func(model.ScanResult))
}

// Runner scans on a fixed interval and ingests the results.
type Runner struct {
	src       Source
	store     *store.Store
	interval  time.Duration
	retention time.Duration
	excluded  func(namespace string) bool
	log       *slog.Logger
	ready     atomic.Bool
}

func NewRunner(src Source, st *store.Store, interval, retention time.Duration,
	excluded func(string) bool, log *slog.Logger) *Runner {
	return &Runner{src: src, store: st, interval: interval, retention: retention, excluded: excluded, log: log}
}

// Ready reports whether at least one scan has been ingested.
func (r *Runner) Ready() bool { return r.ready.Load() }

// Run scans immediately, then every interval, until ctx is cancelled.
func (r *Runner) Run(ctx context.Context) error {
	if b, ok := r.src.(Backfiller); ok {
		start := time.Now()
		n := 0
		b.Backfill(start, r.retention, r.interval, func(s model.ScanResult) { r.ingest(s); n++ })
		r.log.Info("backfilled mock history", "scans", n, "took", time.Since(start).Round(time.Millisecond).String())
	}

	r.scanOnce(ctx)
	t := time.NewTicker(r.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			r.scanOnce(ctx)
		}
	}
}

func (r *Runner) scanOnce(ctx context.Context) {
	// A scan must never overlap the next tick.
	ctx, cancel := context.WithTimeout(ctx, r.interval*9/10)
	defer cancel()

	scan, err := r.src.Scan(ctx)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return // shutting down
		}
		r.log.Error("scan failed", "err", err)
		return
	}
	kept := r.ingest(scan)
	r.ready.Store(true)

	withUsage := 0
	for _, c := range kept.Containers {
		if c.HasUsage {
			withUsage++
		}
	}
	attrs := []any{
		"containers", len(kept.Containers),
		"withUsage", withUsage,
		"duration", kept.Duration.Round(time.Millisecond).String(),
	}
	if len(kept.Errors) > 0 {
		r.log.Warn("scan completed with errors", append(attrs, "errors", kept.Errors)...)
		return
	}
	r.log.Info("scan completed", attrs...)
}

// ingest drops excluded namespaces and stores the rest.
func (r *Runner) ingest(scan model.ScanResult) model.ScanResult {
	if r.excluded != nil {
		kept := scan.Containers[:0:0]
		for _, c := range scan.Containers {
			if !r.excluded(c.Key.Workload.Namespace) {
				kept = append(kept, c)
			}
		}
		scan.Containers = kept
	}
	r.store.Ingest(scan)
	return scan
}
