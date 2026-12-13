package model

import (
	"math"
	"testing"
)

func TestMonthlyCost(t *testing.T) {
	p := Pricing{CPUCoreHour: 0.04, MemoryGiBHour: 0.005, Currency: "USD"}
	// 1 vCPU + 2 GiB for 730h = (0.04 + 0.01) * 730 = 36.5
	got := p.MonthlyCost(Resources{CPUMilli: 1000, MemoryBytes: 2 << 30})
	if math.Abs(got-36.5) > 1e-9 {
		t.Fatalf("MonthlyCost = %v, want 36.5", got)
	}
}

func TestEstimateSavings(t *testing.T) {
	p := Pricing{CPUCoreHour: 0.04, MemoryGiBHour: 0, Currency: "EUR"}
	e := p.Estimate(Resources{CPUMilli: 1000}, Resources{CPUMilli: 250})
	if math.Abs(e.MonthlySavings-0.04*0.75*730) > 1e-9 || e.Currency != "EUR" {
		t.Fatalf("unexpected estimate %+v", e)
	}
}

func TestUtilizationUnsetRequest(t *testing.T) {
	u := UtilizationOf(Resources{CPUMilli: 50, MemoryBytes: 10}, Resources{CPUMilli: 200})
	if u.CPU == nil || *u.CPU != 0.25 {
		t.Fatalf("cpu utilization = %v, want 0.25", u.CPU)
	}
	if u.Memory != nil {
		t.Fatalf("memory utilization should be nil when request is unset")
	}
}

func TestSubClampsAtZero(t *testing.T) {
	r := Resources{CPUMilli: 100, MemoryBytes: 10}.Sub(Resources{CPUMilli: 300, MemoryBytes: 5})
	if r != (Resources{CPUMilli: 0, MemoryBytes: 5}) {
		t.Fatalf("Sub = %+v", r)
	}
}

func TestSeverityOrder(t *testing.T) {
	order := []Category{CategoryInsufficientData, CategoryOptimal, CategoryNoRequests,
		CategoryHeavyBallast, CategoryUnderProvisioned, CategoryDeadWeight}
	for i := 1; i < len(order); i++ {
		if order[i].Severity() <= order[i-1].Severity() {
			t.Fatalf("%s should be more severe than %s", order[i], order[i-1])
		}
	}
}
