// Package api serves KubeBallast's JSON endpoints and mounts the dashboard.
//
//	GET /healthz, /readyz
//	GET /api/v1/report                          full analysis
//	GET /api/v1/summary                         cluster KPIs
//	GET /api/v1/namespaces                      per-namespace totals
//	GET /api/v1/workloads?namespace=&category=&q=   sorted by savings
//	GET /api/v1/workloads/{namespace}/{kind}/{name}
//	GET /api/v1/scan                            last scan metadata
//	GET /api/v1/series                          raw per-container statistics
//	GET /api/v1/series/history?key=ns/Kind/name/container
package api

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/pfurpass/kubeballast/internal/analyzer"
	"github.com/pfurpass/kubeballast/internal/model"
	"github.com/pfurpass/kubeballast/internal/store"
)

// Mounter is implemented by the web UI.
type Mounter interface{ Register(mux *http.ServeMux) }

// Server bundles the dependencies of the HTTP handlers.
type Server struct {
	store *store.Store
	an    *analyzer.Analyzer
	ready func() bool
	ui    Mounter
}

func NewServer(st *store.Store, an *analyzer.Analyzer, ready func() bool, ui Mounter) *Server {
	return &Server{store: st, an: an, ready: ready, ui: ui}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /readyz", s.readyz)

	mux.HandleFunc("GET /api/v1/report", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, s.an.Report())
	})
	mux.HandleFunc("GET /api/v1/summary", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, s.an.Report().Summary)
	})
	mux.HandleFunc("GET /api/v1/namespaces", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, nonNil(s.an.Report().Namespaces))
	})
	mux.HandleFunc("GET /api/v1/workloads", s.workloads)
	mux.HandleFunc("GET /api/v1/workloads/{namespace}/{kind}/{name}", s.workload)

	mux.HandleFunc("GET /api/v1/scan", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, s.store.LastScan())
	})
	mux.HandleFunc("GET /api/v1/series", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, s.store.Snapshot())
	})
	mux.HandleFunc("GET /api/v1/series/history", func(w http.ResponseWriter, r *http.Request) {
		samples, ok := s.store.History(r.URL.Query().Get("key"))
		if !ok {
			writeError(w, http.StatusNotFound, "unknown series key; list keys via /api/v1/series")
			return
		}
		writeJSON(w, http.StatusOK, samples)
	})
	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "unknown endpoint")
	})

	if s.ui != nil {
		s.ui.Register(mux)
	}
	return mux
}

func (s *Server) workloads(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	ns, cat, needle := q.Get("namespace"), q.Get("category"), strings.ToLower(q.Get("q"))
	if cat != "" && !validCategory(cat) {
		writeError(w, http.StatusBadRequest, "unknown category "+cat)
		return
	}
	out := []model.WorkloadAnalysis{}
	for _, wl := range s.an.Report().Workloads {
		if ns != "" && wl.Workload.Namespace != ns {
			continue
		}
		if cat != "" && string(wl.Category) != cat {
			continue
		}
		if needle != "" && !strings.Contains(strings.ToLower(wl.Workload.Namespace+"/"+wl.Workload.Name), needle) {
			continue
		}
		out = append(out, wl)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) workload(w http.ResponseWriter, r *http.Request) {
	ref := model.WorkloadRef{
		Namespace: r.PathValue("namespace"),
		Kind:      model.WorkloadKind(r.PathValue("kind")),
		Name:      r.PathValue("name"),
	}
	for _, wl := range s.an.Report().Workloads {
		if wl.Workload == ref {
			writeJSON(w, http.StatusOK, wl)
			return
		}
	}
	writeError(w, http.StatusNotFound, "workload not found: "+ref.Key())
}

func validCategory(c string) bool {
	switch model.Category(c) {
	case model.CategoryDeadWeight, model.CategoryHeavyBallast, model.CategoryUnderProvisioned,
		model.CategoryNoRequests, model.CategoryOptimal, model.CategoryInsufficientData:
		return true
	}
	return false
}

// readyz turns ready after the first ingested scan, so a Service only routes
// to a pod that has something to show.
func (s *Server) readyz(w http.ResponseWriter, _ *http.Request) {
	if !s.ready() {
		http.Error(w, "waiting for first scan", http.StatusServiceUnavailable)
		return
	}
	w.Write([]byte("ok\n"))
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}
