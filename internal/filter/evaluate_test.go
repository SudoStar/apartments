package filter

import (
	"math"
	"testing"

	"apartments/internal/domain"
)

func intp(i int) *int { return &i }

func TestRangeScore(t *testing.T) {
	r := Range{Min: 60, Max: 80, Tolerance: 10}
	cases := map[float64]float64{70: 1, 60: 1, 80: 1, 55: 0.5, 50: 0, 85: 0.5, 95: 0}
	for v, want := range cases {
		if got := r.Score(v); math.Abs(got-want) > 1e-9 {
			t.Errorf("Score(%v) = %v, want %v", v, got, want)
		}
	}
	pct := Range{Max: 400000, TolerancePct: 10}
	if got := pct.Score(420000); math.Abs(got-0.5) > 1e-9 {
		t.Errorf("pct tolerance: %v", got)
	}
	strict := Range{Max: 100}
	if strict.Score(100.1) != 0 {
		t.Error("no tolerance should be a step")
	}
}

func base() *domain.Listing {
	return &domain.Listing{Price: 400000, Area: 70, Rooms: 3, District: 1070, Floor: intp(2),
		Elevator: domain.Yes, Outdoor: domain.Yes, OutdoorTypes: []string{"Balkon"}, BuildingType: domain.Altbau}
}

func TestHardFilters(t *testing.T) {
	p := &Profile{Hard: Hard{Districts: []int{1070, 1080}, PriceMax: 450000, AreaMin: 60, RoomsMin: 2,
		ExcludeKeywords: []string{"Baurecht"}, ExcludeRented: true, FloorMin: intp(1)}}

	if r := p.Evaluate(base(), nil); !r.Pass {
		t.Fatalf("base should pass: %v", r.Failed)
	}
	tests := map[string]func(*domain.Listing){
		"district": func(l *domain.Listing) { l.District = 1100 },
		"price":    func(l *domain.Listing) { l.Price = 460000 },
		"area":     func(l *domain.Listing) { l.Area = 55 },
		"keyword":  func(l *domain.Listing) { l.Description = "Wohnung im BAURECHT" },
		"rented":   func(l *domain.Listing) { l.Rented = domain.Yes },
		"floor":    func(l *domain.Listing) { l.Floor = intp(0) },
	}
	for name, mut := range tests {
		l := base()
		mut(l)
		if r := p.Evaluate(l, nil); r.Pass {
			t.Errorf("%s: should fail", name)
		}
	}

	// Unknown values pass but are flagged.
	l := base()
	l.Area = 0
	l.Floor = nil
	r := p.Evaluate(l, nil)
	if !r.Pass || len(r.Unverified) != 2 {
		t.Errorf("unknown should pass unverified: pass=%v unverified=%v", r.Pass, r.Unverified)
	}
	p.Hard.StrictUnknown = true
	if r := p.Evaluate(l, nil); r.Pass {
		t.Error("strict_unknown should fail on unknown values")
	}
}

func TestSoftScore(t *testing.T) {
	p := &Profile{Soft: Soft{
		Price:       Range{Max: 380000, TolerancePct: 10, Weight: 2},
		Outdoor:     Pref{Weight: 1},
		BelowMarket: MarketPref{Weight: 1},
	}}
	dev := -15.0
	r := p.Evaluate(base(), &dev)
	// price: 400k vs 380k max with 38k tolerance → 1-20/38 = 0.4737; outdoor 1; market 1
	want := (0.47368*2 + 1 + 1) / 4 * 100
	if math.Abs(r.Score-want) > 0.1 {
		t.Errorf("score = %v, want ≈ %v (%+v)", r.Score, want, r.Parts)
	}

	// Unknown values score neutral 0.5.
	l := base()
	l.Outdoor = domain.Unknown
	l.OutdoorTypes = nil
	r = p.Evaluate(l, nil)
	for _, pt := range r.Parts {
		if (pt.Name == "outdoor" || pt.Name == "vs. market") && (!pt.Unknown || pt.Score != 0.5) {
			t.Errorf("%s should be unknown/0.5: %+v", pt.Name, pt)
		}
	}
}

func TestElevatorNotNeededLowFloor(t *testing.T) {
	p := &Profile{Soft: Soft{Elevator: ElevatorPref{Pref: Pref{Weight: 1}, NotNeededUpToFloor: intp(1)}}}
	l := base()
	l.Elevator = domain.No
	l.Floor = intp(1)
	if r := p.Evaluate(l, nil); r.Score != 100 {
		t.Errorf("1st floor without elevator should be fine: %v", r.Parts)
	}
	l.Floor = intp(4)
	if r := p.Evaluate(l, nil); r.Score != 0 {
		t.Errorf("4th floor without elevator should score 0: %v", r.Parts)
	}
}

func TestKeywordsAndAvoid(t *testing.T) {
	p := &Profile{Soft: Soft{Keywords: []KeywordPref{
		{Words: []string{"Fernwärme"}, Weight: 1},
		{Words: []string{"Straßenseitig"}, Weight: 1, Avoid: true},
	}}}
	l := base()
	l.Description = "Heizung: FERNWAERME, ruhige Hoflage"
	if r := p.Evaluate(l, nil); r.Score != 100 {
		t.Errorf("score = %v %+v", r.Score, r.Parts)
	}
}

func TestValidate(t *testing.T) {
	bad := &Profile{Hard: Hard{Districts: []int{1035, 4020}, PriceMin: 500, PriceMax: 100}, Soft: Soft{Area: Range{Weight: 1}}}
	if err := bad.Validate(); err == nil {
		t.Error("expected validation errors")
	}
	good := &Profile{Hard: Hard{Districts: []int{1030}}, Soft: Soft{Area: Range{Min: 60, Weight: 1}}}
	if err := good.Validate(); err != nil {
		t.Error(err)
	}
}

func TestFormatThousands(t *testing.T) {
	if got := FormatThousands(1234567); got != "1.234.567" {
		t.Error(got)
	}
	if got := FormatThousands(999); got != "999" {
		t.Error(got)
	}
}
