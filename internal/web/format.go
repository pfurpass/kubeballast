package web

import (
	"fmt"
	"html/template"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/pfurpass/kubeballast/internal/model"
)

// category is the presentation of a model.Category. Status colors are never
// the only signal: every badge has a distinct icon shape and a label.
type category struct {
	Value, Label, Hint string
	Tone               string // CSS modifier: critical | serious | warning | good | neutral
	Icon               string // template name of the icon
}

var categoryOrder = []model.Category{
	model.CategoryDeadWeight, model.CategoryHeavyBallast, model.CategoryUnderProvisioned,
	model.CategoryNoRequests, model.CategoryOptimal, model.CategoryInsufficientData,
}

var categories = map[model.Category]category{
	model.CategoryDeadWeight:       {"DeadWeight", "Dead weight", "Idle for hours. Scale it down or remove it.", "critical", "icon-dead"},
	model.CategoryHeavyBallast:     {"HeavyBallast", "Heavy ballast", "Uses a fraction of what it reserves.", "serious", "icon-ballast"},
	model.CategoryUnderProvisioned: {"UnderProvisioned", "Under-provisioned", "Regularly needs more than it reserves.", "warning", "icon-under"},
	model.CategoryNoRequests:       {"NoRequests", "No requests", "Reserves nothing, so it is evicted first.", "neutral", "icon-none"},
	model.CategoryOptimal:          {"Optimal", "Right-sized", "Reservation matches real use.", "good", "icon-ok"},
	model.CategoryInsufficientData: {"InsufficientData", "Collecting data", "Not enough samples for a verdict yet.", "neutral", "icon-wait"},
}

var funcs = template.FuncMap{
	"pctw": func(v float64) template.CSS { // width/left values for inline styles
		return template.CSS(strconv.FormatFloat(math.Max(0, math.Min(v, 100)), 'f', 2, 64) + "%")
	},
	"since":   since,
	"clock":   func(t time.Time) string { return t.Local().Format("15:04:05") },
	"hours":   func(d time.Duration) string { return roundDuration(d) },
	"kind":    func(k model.WorkloadKind) string { return string(k) },
	"money":   money,
	"percent": percent,
	"wide":    func(v float64) bool { return v >= 14 }, // segment wide enough for an inside label
	"lower":   strings.ToLower,
	"add":     func(a, b int) int { return a + b },
}

var symbols = map[string]string{"USD": "$", "EUR": "€", "GBP": "£", "CHF": "CHF "}

// money: "$1,234" from 100 up, "$6.87" below, "−$3.65" for negatives.
func money(v float64, currency string) string {
	sign := ""
	if v < -0.005 {
		sign, v = "−", -v
	}
	var num string
	if v >= 100 {
		num = thousands(int64(math.Round(v)))
	} else {
		num = strconv.FormatFloat(v, 'f', 2, 64)
	}
	if sym, ok := symbols[currency]; ok {
		return sign + sym + num
	}
	return sign + num + " " + currency
}

func thousands(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func percent(f float64) string {
	if f > 0 && f < 0.01 {
		return "<1%"
	}
	return fmt.Sprintf("%.0f%%", f*100)
}

func roundDuration(d time.Duration) string {
	switch {
	case d >= time.Hour:
		return fmt.Sprintf("%.0f h", math.Round(d.Hours()))
	case d >= time.Minute:
		return fmt.Sprintf("%.0f min", d.Minutes())
	default:
		return "under a minute"
	}
}

func since(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := time.Since(t)
	if d < time.Minute {
		return "just now"
	}
	return roundDuration(d) + " ago"
}
