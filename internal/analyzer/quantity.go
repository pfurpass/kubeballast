package analyzer

import (
	"fmt"
	"math"
	"strconv"
)

const mib = 1 << 20

// roundCPU rounds millicores up to a step that reads naturally in YAML:
// 5m below 100m, 10m below 1 core, 50m above.
func roundCPU(m float64) int64 {
	if m <= 0 {
		return 0
	}
	step := 50.0
	switch {
	case m < 100:
		step = 5
	case m < 1000:
		step = 10
	}
	return int64(math.Ceil(m/step) * step)
}

// roundMemory rounds bytes up to whole MiB in steps of 8Mi (<=256Mi),
// 32Mi (<=2Gi) or 128Mi.
func roundMemory(b float64) int64 {
	if b <= 0 {
		return 0
	}
	mi := math.Ceil(b / mib)
	step := 128.0
	switch {
	case mi <= 256:
		step = 8
	case mi <= 2048:
		step = 32
	}
	return int64(math.Ceil(mi/step)*step) * mib
}

// FormatCPU renders millicores like kubectl: "1", "1500m", "250m".
func FormatCPU(m int64) string {
	if m%1000 == 0 {
		return strconv.FormatInt(m/1000, 10)
	}
	return strconv.FormatInt(m, 10) + "m"
}

// FormatMemory renders bytes as Gi when exact, else Mi (rounded up), else Ki.
func FormatMemory(b int64) string {
	switch {
	case b == 0:
		return "0"
	case b%(1<<30) == 0:
		return strconv.FormatInt(b>>30, 10) + "Gi"
	case b%mib == 0:
		return strconv.FormatInt(b/mib, 10) + "Mi"
	case b >= mib:
		return strconv.FormatInt((b+mib-1)/mib, 10) + "Mi"
	default:
		return strconv.FormatInt((b+1023)/1024, 10) + "Ki"
	}
}

// HumanCPU is for prose and the UI: "0.25 vCPU" style above 1 core.
func HumanCPU(m int64) string {
	if m >= 1000 {
		return fmt.Sprintf("%.1f vCPU", float64(m)/1000)
	}
	return fmt.Sprintf("%dm", m)
}

// HumanMemory is for prose and the UI: "1.5 GiB", "96 MiB".
func HumanMemory(b int64) string {
	if b >= 1<<30 {
		return fmt.Sprintf("%.1f GiB", float64(b)/(1<<30))
	}
	return fmt.Sprintf("%d MiB", (b+mib-1)/mib)
}
