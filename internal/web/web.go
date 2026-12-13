// Package web serves the embedded KubeBallast dashboard (html/template +
// HTMX + Tailwind via CDN). Everything is compiled into the binary.
package web

import (
	"bytes"
	"embed"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/pfurpass/kubeballast/internal/analyzer"
	"github.com/pfurpass/kubeballast/internal/model"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

// UI renders the dashboard from the analyzer's current report.
type UI struct {
	an  *analyzer.Analyzer
	tpl *template.Template
	log *slog.Logger
}

func New(an *analyzer.Analyzer, log *slog.Logger) (*UI, error) {
	tpl, err := template.New("").Funcs(funcs).ParseFS(templateFS, "templates/*.html")
	if err != nil {
		return nil, err
	}
	return &UI{an: an, tpl: tpl, log: log}, nil
}

// Register mounts the UI routes.
func (u *UI) Register(mux *http.ServeMux) {
	static, _ := fs.Sub(staticFS, "static")
	files := http.StripPrefix("/static/", http.FileServerFS(static))
	mux.Handle("GET /static/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		maxAge := "300"
		if strings.HasPrefix(r.URL.Path, "/static/vendor/") {
			maxAge = "86400" // third-party files change only with a new version
		}
		w.Header().Set("Cache-Control", "public, max-age="+maxAge)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		files.ServeHTTP(w, r)
	}))
	mux.HandleFunc("GET /{$}", u.index)
	mux.HandleFunc("GET /ui/summary", u.summary)
	mux.HandleFunc("GET /ui/workload", u.drawer)
}

// index serves the full page, or only the table when HTMX swaps #workloads,
// so filter URLs (?ns=shop&cat=DeadWeight) stay shareable and reloadable.
func (u *UI) index(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Vary", "HX-Request, HX-Target")
	vm := u.page(r)
	if r.Header.Get("HX-Request") == "true" && r.Header.Get("HX-Target") == "workloads" {
		vm.Partial = true
		u.render(w, "workloads", vm)
		return
	}
	u.render(w, "page", vm)
}

func (u *UI) summary(w http.ResponseWriter, r *http.Request) {
	u.render(w, "summary", u.page(r))
}

func (u *UI) drawer(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("key")
	rep := u.an.Report()
	for _, wl := range rep.Workloads {
		if wl.Workload.Key() == key {
			u.render(w, "drawer", newDrawer(wl, rep))
			return
		}
	}
	// 200 so HTMX swaps the message in; the workload may have just ended.
	u.render(w, "drawer-missing", key)
}

// contentSecurityPolicy allows only same-origin resources: every script,
// stylesheet and font is embedded in the binary. Inline styles stay allowed
// for the width/position attributes of the bars and for Tailwind's runtime
// stylesheet.
const contentSecurityPolicy = "default-src 'self'; script-src 'self'; " +
	"style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; " +
	"connect-src 'self'; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'"

// render buffers the output so a template error never sends half a page.
func (u *UI) render(w http.ResponseWriter, name string, data any) {
	var buf bytes.Buffer
	if err := u.tpl.ExecuteTemplate(&buf, name, data); err != nil {
		u.log.Error("render template", "template", name, "err", err)
		http.Error(w, "could not render page", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", contentSecurityPolicy)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	_, _ = buf.WriteTo(w)
}

// ---- view models --------------------------------------------------------

type filters struct{ NS, Cat, Q string }

func (f filters) Active() bool { return f.NS != "" || f.Cat != "" || f.Q != "" }

type chip struct {
	Value, Label string
	Count        int
	Selected     bool
}

type pageVM struct {
	R          model.Report
	F          filters
	Hero       hero
	Namespaces []string
	Chips      []chip
	Rows       []row
	Collecting bool // not enough samples yet for verdicts
	Partial    bool // HTMX table refresh: chips are swapped out of band
}

func (u *UI) page(r *http.Request) pageVM {
	rep := u.an.Report()
	q := r.URL.Query()
	f := filters{NS: q.Get("ns"), Cat: q.Get("cat"), Q: strings.TrimSpace(q.Get("q"))}
	vm := pageVM{R: rep, F: f, Hero: newHero(rep)}

	counts := map[model.Category]int{}
	needle := strings.ToLower(f.Q)
	for _, wl := range rep.Workloads {
		if !slices.Contains(vm.Namespaces, wl.Workload.Namespace) {
			vm.Namespaces = append(vm.Namespaces, wl.Workload.Namespace)
		}
		if f.NS != "" && wl.Workload.Namespace != f.NS {
			continue
		}
		if needle != "" && !strings.Contains(strings.ToLower(wl.Workload.Namespace+"/"+wl.Workload.Name), needle) {
			continue
		}
		counts[wl.Category]++
		if f.Cat != "" && string(wl.Category) != f.Cat {
			continue
		}
		vm.Rows = append(vm.Rows, newRow(wl))
	}
	slices.Sort(vm.Namespaces)

	total := 0
	for _, n := range counts {
		total += n
	}
	vm.Chips = append(vm.Chips, chip{Value: "", Label: "All", Count: total, Selected: f.Cat == ""})
	for _, c := range categoryOrder {
		if counts[c] > 0 || f.Cat == string(c) {
			vm.Chips = append(vm.Chips, chip{Value: string(c), Label: categories[c].Label, Count: counts[c], Selected: f.Cat == string(c)})
		}
	}
	vm.Collecting = len(rep.Workloads) > 0 && rep.Summary.ByCategory[model.CategoryInsufficientData] == len(rep.Workloads)
	return vm
}

// hero is the headline: what could be released, and how the requested
// capacity splits into used, headroom and ballast.
type hero struct {
	Savings, Extra, Net, Current string
	HasExtra                     bool
	Resize, Remove               int
	CPU, Memory                  loadLine
}

type loadLine struct {
	Label                     string
	Requested, Used, Ballast  string
	UsedPct, HeadPct, BallPct float64 // segment widths in %
	UsedShare, BallastShare   string  // "25%"
	Empty                     bool
}

func newHero(rep model.Report) hero {
	var gross, extra float64
	h := hero{}
	for _, wl := range rep.Workloads {
		switch s := wl.Cost.MonthlySavings; {
		case s > 0:
			gross += s
		case s < 0:
			extra -= s
		}
		switch wl.Category {
		case model.CategoryDeadWeight:
			h.Remove++
		case model.CategoryHeavyBallast:
			h.Resize++
		}
	}
	cur := rep.Pricing.Currency
	h.Savings, h.Extra, h.Net = money(gross, cur), money(extra, cur), money(gross-extra, cur)
	h.Current = money(rep.Summary.Cost.CurrentMonthly, cur)
	h.HasExtra = extra > 0.005
	s := rep.Summary
	h.CPU = newLoadLine("CPU", s.Requested.CPUMilli, s.AvgUsage.CPUMilli, s.Ballast.CPUMilli, analyzer.HumanCPU)
	h.Memory = newLoadLine("Memory", s.Requested.MemoryBytes, s.AvgUsage.MemoryBytes, s.Ballast.MemoryBytes, analyzer.HumanMemory)
	return h
}

func newLoadLine(label string, req, used, ballast int64, f func(int64) string) loadLine {
	l := loadLine{Label: label, Requested: f(req), Used: f(used), Ballast: f(ballast)}
	if req <= 0 {
		l.Empty = true
		return l
	}
	ballast = min(ballast, req)
	used = min(used, req-ballast)
	head := req - ballast - used
	pct := func(v int64) float64 { return 100 * float64(v) / float64(req) }
	l.UsedPct, l.HeadPct, l.BallPct = pct(used), pct(head), pct(ballast)
	l.UsedShare, l.BallastShare = percent(l.UsedPct/100), percent(l.BallPct/100)
	return l
}

type row struct {
	W        model.WorkloadAnalysis
	Key      string
	Cat      category
	CPU, Mem meter
	Savings  string
	Negative bool
	Zero     bool
}

func newRow(wl model.WorkloadAnalysis) row {
	n := int64(wl.Replicas)
	var rec model.Resources
	for _, c := range wl.Containers {
		r := c.Spec.Requests
		if c.Recommendation != nil {
			r = c.Recommendation.Recommended.Requests
		}
		rec = rec.Add(r.Mul(n))
	}
	return row{
		W:        wl,
		Key:      wl.Workload.Key(),
		Cat:      categories[wl.Category],
		CPU:      newMeter(wl.AvgUsage.CPUMilli, wl.Requested.CPUMilli, rec.CPUMilli, analyzer.HumanCPU),
		Mem:      newMeter(wl.AvgUsage.MemoryBytes, wl.Requested.MemoryBytes, rec.MemoryBytes, analyzer.HumanMemory),
		Savings:  money(wl.Cost.MonthlySavings, wl.Cost.Currency),
		Negative: wl.Cost.MonthlySavings < -0.005,
		Zero:     wl.Cost.MonthlySavings > -0.005 && wl.Cost.MonthlySavings < 0.005,
	}
}

// meter: the track is the request, the fill is average use, the tick is the
// recommended request. All three share one scale per row.
type meter struct {
	HasRequest              bool
	AvgPct, ReqPct, RecPct  float64
	Text, Title, RecChanged string
}

func newMeter(avg, req, rec int64, f func(int64) string) meter {
	top := max(avg, req, rec, 1)
	pct := func(v int64) float64 { return 100 * float64(v) / float64(top) }
	m := meter{HasRequest: req > 0, AvgPct: pct(avg), ReqPct: pct(req), RecPct: pct(rec)}
	if req > 0 {
		m.Text = f(avg) + " of " + f(req)
		m.Title = "Average use " + f(avg) + ", requested " + f(req) + ", recommended " + f(rec)
	} else {
		m.Text = f(avg) + ", no request"
		m.Title = "Average use " + f(avg) + ", no request set, recommended " + f(rec)
	}
	if rec != req {
		m.RecChanged = f(rec)
	}
	return m
}

// drawer shows one workload's containers: verdict, numbers and YAML.
type drawerVM struct {
	W          model.WorkloadAnalysis
	Cat        category
	Savings    string
	Negative   bool
	Containers []containerVM
	Pricing    model.Pricing
	Margin     string
}

type containerVM struct {
	C        model.ContainerAnalysis
	Cat      category
	Stats    [2]statRow
	Rec      *model.Recommendation
	Savings  string
	Negative bool
}

type statRow struct{ Label, Avg, P95, Peak, Request, Recommended string }

func newDrawer(wl model.WorkloadAnalysis, rep model.Report) drawerVM {
	d := drawerVM{
		W: wl, Cat: categories[wl.Category], Pricing: rep.Pricing,
		Savings: money(wl.Cost.MonthlySavings, wl.Cost.Currency), Negative: wl.Cost.MonthlySavings < -0.005,
		Margin: percent(rep.Thresholds.SafetyMargin),
	}
	for _, c := range wl.Containers {
		cv := containerVM{C: c, Cat: categories[c.Category], Rec: c.Recommendation}
		n := float64(wl.Replicas)
		cv.Savings = money(c.Cost.MonthlySavings*n, c.Cost.Currency)
		cv.Negative = c.Cost.MonthlySavings < -0.005
		recReq := c.Spec.Requests
		if c.Recommendation != nil {
			recReq = c.Recommendation.Recommended.Requests
		}
		orNone := func(v int64, f func(int64) string) string {
			if v == 0 {
				return "none"
			}
			return f(v)
		}
		st := c.Stats
		cv.Stats = [2]statRow{
			{"CPU", analyzer.FormatCPU(st.Avg.CPUMilli), analyzer.FormatCPU(st.P95.CPUMilli), analyzer.FormatCPU(st.Peak.CPUMilli),
				orNone(c.Spec.Requests.CPUMilli, analyzer.FormatCPU), analyzer.FormatCPU(recReq.CPUMilli)},
			{"Memory", analyzer.FormatMemory(st.Avg.MemoryBytes), analyzer.FormatMemory(st.P95.MemoryBytes), analyzer.FormatMemory(st.Peak.MemoryBytes),
				orNone(c.Spec.Requests.MemoryBytes, analyzer.FormatMemory), analyzer.FormatMemory(recReq.MemoryBytes)},
		}
		d.Containers = append(d.Containers, cv)
	}
	return d
}
