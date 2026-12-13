package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pfurpass/kubeballast/internal/analyzer"
	"github.com/pfurpass/kubeballast/internal/collector"
	"github.com/pfurpass/kubeballast/internal/config"
	"github.com/pfurpass/kubeballast/internal/model"
	"github.com/pfurpass/kubeballast/internal/store"
	"github.com/pfurpass/kubeballast/internal/web"
)

// newTestServer backfills 24h of mock data and returns the full handler.
func newTestServer(t *testing.T, ready bool) http.Handler {
	t.Helper()
	cfg := config.Default()
	st := store.New(cfg.HistoryCapacity(), cfg.Retention)
	mock := collector.NewMockSource()
	mock.Backfill(time.Now(), cfg.Retention, cfg.ScrapeInterval, func(s model.ScanResult) {
		kept := s.Containers[:0:0]
		for _, c := range s.Containers {
			if !cfg.IsExcluded(c.Key.Workload.Namespace) {
				kept = append(kept, c)
			}
		}
		s.Containers = kept
		st.Ingest(s)
	})
	an := analyzer.New(st, analyzer.Settings{Pricing: cfg.Pricing, Thresholds: cfg.Thresholds, Interval: cfg.ScrapeInterval, Mock: true})
	ui, err := web.New(an, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return NewServer(st, an, func() bool { return ready }, ui).Handler()
}

func get(t *testing.T, h http.Handler, url string, hdr ...string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, url, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestReadiness(t *testing.T) {
	if c := get(t, newTestServer(t, false), "/readyz").Code; c != http.StatusServiceUnavailable {
		t.Fatalf("readyz before first scan = %d", c)
	}
	if c := get(t, newTestServer(t, true), "/readyz").Code; c != http.StatusOK {
		t.Fatalf("readyz = %d", c)
	}
}

func TestJSONEndpoints(t *testing.T) {
	h := newTestServer(t, true)

	var wls []model.WorkloadAnalysis
	rec := get(t, h, "/api/v1/workloads?category=DeadWeight")
	if err := json.Unmarshal(rec.Body.Bytes(), &wls); err != nil || len(wls) != 3 {
		t.Fatalf("dead weight workloads: %d (%v) %s", len(wls), err, rec.Body.String()[:min(200, rec.Body.Len())])
	}
	if c := get(t, h, "/api/v1/workloads?category=Nope").Code; c != http.StatusBadRequest {
		t.Errorf("bad category = %d", c)
	}
	rec = get(t, h, "/api/v1/workloads/shop/Deployment/frontend")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"recommendedYaml"`) {
		t.Errorf("single workload = %d", rec.Code)
	}
	if c := get(t, h, "/api/v1/workloads/shop/Deployment/ghost").Code; c != http.StatusNotFound {
		t.Errorf("missing workload = %d", c)
	}
	if c := get(t, h, "/api/v1/nope").Code; c != http.StatusNotFound {
		t.Errorf("unknown api path = %d", c)
	}
	var rep model.Report
	if err := json.Unmarshal(get(t, h, "/api/v1/report").Body.Bytes(), &rep); err != nil || rep.Summary.WorkloadCount != 12 {
		t.Errorf("report: %v, workloads %d", err, rep.Summary.WorkloadCount)
	}
}

func TestDashboard(t *testing.T) {
	h := newTestServer(t, true)

	page := get(t, h, "/")
	body := page.Body.String()
	if page.Code != http.StatusOK || !strings.HasPrefix(body, "<!doctype html>") {
		t.Fatalf("page = %d", page.Code)
	}
	for _, want := range []string{"Could be released each month", "legacy-api", `id="chips"`, "Mock data"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, "hx-swap-oob") {
		t.Error("full page must not contain out-of-band swaps")
	}

	part := get(t, h, "/?ns=dev", "HX-Request", "true", "HX-Target", "workloads").Body.String()
	if strings.Contains(part, "<!doctype") || !strings.Contains(part, `hx-swap-oob="true"`) {
		t.Error("htmx request must get the table partial with out-of-band chips")
	}
	if strings.Contains(part, "frontend") || !strings.Contains(part, "debug-toolbox") {
		t.Error("namespace filter not applied")
	}

	empty := get(t, h, "/?q=does-not-exist", "HX-Request", "true", "HX-Target", "workloads").Body.String()
	if !strings.Contains(empty, "No workloads match these filters.") {
		t.Error("empty state missing")
	}

	drawer := get(t, h, "/ui/workload?key=shop/Deployment/legacy-api").Body.String()
	for _, want := range []string{"Copy YAML", "kubectl -n shop scale deployment legacy-api --replicas=0", "Recommended"} {
		if !strings.Contains(drawer, want) {
			t.Errorf("drawer lacks %q", want)
		}
	}
	// html/template must escape the JSON in the patch command attribute.
	if strings.Contains(drawer, `data-copy="kubectl -n shop patch deployment legacy-api --type strategic -p '{"spec`) {
		t.Error("patch command not escaped in attribute")
	}
	if !strings.Contains(get(t, h, "/ui/workload?key=x/Pod/gone").Body.String(), "Workload not found") {
		t.Error("missing workload message")
	}
	for _, asset := range []string{"/static/app.css", "/static/vendor/htmx-2.0.4.min.js",
		"/static/vendor/tailwindcss-browser-4.1.13.js", "/static/vendor/fonts/fonts.css",
		"/static/vendor/fonts/atkinson-hyperlegible-next-latin.woff2"} {
		if c := get(t, h, asset).Code; c != http.StatusOK {
			t.Errorf("%s = %d", asset, c)
		}
	}
	// Everything the page loads must come from the binary itself.
	if strings.Contains(body, "https://") {
		t.Error("page still references an external URL")
	}
	if csp := page.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") {
		t.Errorf("missing CSP header: %q", csp)
	}
	if c := get(t, h, "/ui/summary").Code; c != http.StatusOK {
		t.Errorf("summary partial = %d", c)
	}
}
