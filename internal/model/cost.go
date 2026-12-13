package model

// HoursPerMonth is the usual cloud-billing month (365 * 24 / 12).
const HoursPerMonth = 730.0

const bytesPerGiB = 1 << 30

// Pricing holds the list prices used for estimates. Memory is priced per GiB,
// matching how Kubernetes quantities ("Mi", "Gi") are written.
type Pricing struct {
	CPUCoreHour   float64 `json:"cpuCoreHour"`   // price per vCPU per hour
	MemoryGiBHour float64 `json:"memoryGiBHour"` // price per GiB RAM per hour
	Currency      string  `json:"currency"`      // ISO code, display only
}

// MonthlyCost prices a reservation (normally requests) for one month.
func (p Pricing) MonthlyCost(r Resources) float64 {
	cpu := float64(r.CPUMilli) / 1000 * p.CPUCoreHour
	mem := float64(r.MemoryBytes) / bytesPerGiB * p.MemoryGiBHour
	return (cpu + mem) * HoursPerMonth
}

// CostEstimate compares what is reserved today with what is recommended.
type CostEstimate struct {
	CurrentMonthly     float64 `json:"currentMonthly"`
	RecommendedMonthly float64 `json:"recommendedMonthly"`
	MonthlySavings     float64 `json:"monthlySavings"` // may be negative when a workload is under-provisioned
	Currency           string  `json:"currency"`
}

// Estimate builds a CostEstimate from current and recommended requests.
func (p Pricing) Estimate(current, recommended Resources) CostEstimate {
	cur, rec := p.MonthlyCost(current), p.MonthlyCost(recommended)
	return CostEstimate{CurrentMonthly: cur, RecommendedMonthly: rec, MonthlySavings: cur - rec, Currency: p.Currency}
}

// Add sums two estimates (same currency assumed).
func (c CostEstimate) Add(o CostEstimate) CostEstimate {
	cur := c.Currency
	if cur == "" {
		cur = o.Currency
	}
	return CostEstimate{
		CurrentMonthly:     c.CurrentMonthly + o.CurrentMonthly,
		RecommendedMonthly: c.RecommendedMonthly + o.RecommendedMonthly,
		MonthlySavings:     c.MonthlySavings + o.MonthlySavings,
		Currency:           cur,
	}
}
