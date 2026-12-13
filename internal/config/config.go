// Package config loads KubeBallast's settings.
// Precedence: built-in defaults < KUBEBALLAST_* environment variables < flags.
package config

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pfurpass/kubeballast/internal/model"
)

type Config struct {
	ListenAddr         string
	Kubeconfig         string // empty = in-cluster config
	Mock               bool   // serve generated data, no cluster needed
	ScrapeInterval     time.Duration
	Retention          time.Duration
	ExcludedNamespaces []string
	Pricing            model.Pricing
	Thresholds         model.Thresholds
}

// HistoryCapacity is the ring buffer size per container (24h / 60s = 1440).
func (c Config) HistoryCapacity() int {
	return int(c.Retention / c.ScrapeInterval)
}

// IsExcluded reports whether a namespace should be skipped by the collector.
func (c Config) IsExcluded(ns string) bool {
	return slices.Contains(c.ExcludedNamespaces, ns)
}

// Default returns the built-in defaults. Prices are rough on-demand list
// prices for general-purpose instances, split into a CPU and a RAM share;
// override them with your provider's rates.
func Default() Config {
	return Config{
		ListenAddr:         ":8080",
		ScrapeInterval:     60 * time.Second,
		Retention:          24 * time.Hour,
		ExcludedNamespaces: []string{"kube-system"},
		Pricing: model.Pricing{
			CPUCoreHour:   0.0316,
			MemoryGiBHour: 0.0042,
			Currency:      "USD",
		},
		Thresholds: model.Thresholds{
			HeavyBallastRatio:  0.30,
			DeadWeightCPUMilli: 5,
			DeadWeightWindow:   6 * time.Hour,
			MinSamples:         10,
			SafetyMargin:       0.20,
			MinCPUMilli:        10,
			MinMemoryBytes:     32 << 20,
		},
	}
}

// Load builds the config from defaults, environment and command-line args.
func Load(args []string) (Config, error) {
	c := Default()
	if err := c.applyEnv(os.LookupEnv); err != nil {
		return c, err
	}

	fs := flag.NewFlagSet("kubeballast", flag.ContinueOnError)
	fs.StringVar(&c.ListenAddr, "listen", c.ListenAddr, "HTTP listen address")
	fs.StringVar(&c.Kubeconfig, "kubeconfig", c.Kubeconfig, "path to kubeconfig (empty: in-cluster)")
	fs.BoolVar(&c.Mock, "mock", c.Mock, "serve mock data, no cluster required")
	fs.DurationVar(&c.ScrapeInterval, "scrape-interval", c.ScrapeInterval, "collector interval")
	fs.DurationVar(&c.Retention, "retention", c.Retention, "history kept in memory")
	excl := fs.String("exclude-namespaces", strings.Join(c.ExcludedNamespaces, ","), "comma-separated namespaces to skip")
	if err := fs.Parse(args); err != nil {
		return c, err
	}
	c.ExcludedNamespaces = splitList(*excl)

	return c, c.Validate()
}

// envVar binds a KUBEBALLAST_* variable to a parser.
type envVar struct {
	name  string
	parse func(string) error
}

func (c *Config) applyEnv(lookup func(string) (string, bool)) error {
	vars := []envVar{
		{"LISTEN_ADDR", str(&c.ListenAddr)},
		{"MOCK", boolean(&c.Mock)},
		{"SCRAPE_INTERVAL", duration(&c.ScrapeInterval)},
		{"RETENTION", duration(&c.Retention)},
		{"EXCLUDE_NAMESPACES", func(v string) error { c.ExcludedNamespaces = splitList(v); return nil }},
		{"PRICE_CPU_HOUR", float(&c.Pricing.CPUCoreHour)},
		{"PRICE_MEMORY_GIB_HOUR", float(&c.Pricing.MemoryGiBHour)},
		{"CURRENCY", str(&c.Pricing.Currency)},
		{"HEAVY_BALLAST_RATIO", float(&c.Thresholds.HeavyBallastRatio)},
		{"DEAD_WEIGHT_CPU_MILLI", integer(&c.Thresholds.DeadWeightCPUMilli)},
		{"DEAD_WEIGHT_WINDOW", duration(&c.Thresholds.DeadWeightWindow)},
		{"SAFETY_MARGIN", float(&c.Thresholds.SafetyMargin)},
	}
	if v, ok := lookup("KUBECONFIG"); ok {
		c.Kubeconfig = v
	}
	var errs []error
	for _, ev := range vars {
		name := "KUBEBALLAST_" + ev.name
		if v, ok := lookup(name); ok && v != "" {
			if err := ev.parse(v); err != nil {
				errs = append(errs, fmt.Errorf("%s=%q: %w", name, v, err))
			}
		}
	}
	return errors.Join(errs...)
}

// Validate rejects settings that would break the collector or the analyzer.
func (c Config) Validate() error {
	var errs []error
	if c.ScrapeInterval < time.Second {
		errs = append(errs, errors.New("scrape interval must be at least 1s"))
	}
	if c.Retention < c.ScrapeInterval {
		errs = append(errs, errors.New("retention must be at least one scrape interval"))
	}
	if r := c.Thresholds.HeavyBallastRatio; r <= 0 || r >= 1 {
		errs = append(errs, fmt.Errorf("heavy ballast ratio must be in (0,1), got %v", r))
	}
	if c.Thresholds.SafetyMargin < 0 {
		errs = append(errs, errors.New("safety margin must not be negative"))
	}
	if c.Pricing.CPUCoreHour < 0 || c.Pricing.MemoryGiBHour < 0 {
		errs = append(errs, errors.New("prices must not be negative"))
	}
	if c.Thresholds.DeadWeightWindow > c.Retention {
		errs = append(errs, errors.New("dead weight window cannot exceed retention"))
	}
	return errors.Join(errs...)
}

func splitList(s string) []string {
	var out []string
	for p := range strings.SplitSeq(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func str(p *string) func(string) error { return func(v string) error { *p = v; return nil } }

func boolean(p *bool) func(string) error {
	return func(v string) (err error) { *p, err = strconv.ParseBool(v); return }
}

func duration(p *time.Duration) func(string) error {
	return func(v string) (err error) { *p, err = time.ParseDuration(v); return }
}

func float(p *float64) func(string) error {
	return func(v string) (err error) { *p, err = strconv.ParseFloat(v, 64); return }
}

func integer(p *int64) func(string) error {
	return func(v string) (err error) { *p, err = strconv.ParseInt(v, 10, 64); return }
}
