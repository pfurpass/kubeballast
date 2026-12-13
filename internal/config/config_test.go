package config

import (
	"slices"
	"testing"
	"time"
)

func TestDefaultsAreValid(t *testing.T) {
	c := Default()
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := c.HistoryCapacity(); got != 1440 {
		t.Fatalf("HistoryCapacity = %d, want 1440", got)
	}
}

func TestEnvThenFlagsPrecedence(t *testing.T) {
	t.Setenv("KUBEBALLAST_SCRAPE_INTERVAL", "30s")
	t.Setenv("KUBEBALLAST_EXCLUDE_NAMESPACES", "kube-system, monitoring ,")
	t.Setenv("KUBEBALLAST_PRICE_CPU_HOUR", "0.05")

	c, err := Load([]string{"--scrape-interval=15s", "--mock"})
	if err != nil {
		t.Fatal(err)
	}
	if c.ScrapeInterval != 15*time.Second {
		t.Errorf("flag should win over env: got %v", c.ScrapeInterval)
	}
	if !slices.Equal(c.ExcludedNamespaces, []string{"kube-system", "monitoring"}) {
		t.Errorf("excluded = %q", c.ExcludedNamespaces)
	}
	if c.Pricing.CPUCoreHour != 0.05 || !c.Mock {
		t.Errorf("env/flag not applied: %+v", c)
	}
	if !c.IsExcluded("monitoring") || c.IsExcluded("default") {
		t.Errorf("IsExcluded wrong")
	}
}

func TestInvalidEnvIsReported(t *testing.T) {
	t.Setenv("KUBEBALLAST_HEAVY_BALLAST_RATIO", "abc")
	if _, err := Load(nil); err == nil {
		t.Fatal("expected error for unparsable env var")
	}
}

func TestValidateRejectsBadRatio(t *testing.T) {
	c := Default()
	c.Thresholds.HeavyBallastRatio = 1.5
	if c.Validate() == nil {
		t.Fatal("expected validation error")
	}
}
