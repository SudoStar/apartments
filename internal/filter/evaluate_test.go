package filter

import (
	"math"
	"strings"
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

func transitPart(t *testing.T, p *Profile, l *domain.Listing) Part {
	t.Helper()
	for _, pt := range p.Evaluate(l, nil).Parts {
		if pt.Name == "public transport" {
			return pt
		}
	}
	t.Fatal("no public transport part")
	return Part{}
}

func TestTransitScore(t *testing.T) {
	p := &Profile{Soft: Soft{Transit: TransitPref{Weight: 2}}}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}

	// Next to U6 Gumpendorfer Straße: full points.
	l := base()
	l.Lat, l.Lon, l.GeoPrecision = 48.1908, 16.3378, "address"
	if pt := transitPart(t, p, l); pt.Score != 1 || pt.Unknown || !strings.Contains(pt.Note, "U6") {
		t.Errorf("at U6: %+v", pt)
	}

	// Nothing known: neutral.
	if pt := transitPart(t, p, base()); !pt.Unknown || pt.Score != unknownScore {
		t.Errorf("unknown: %+v", pt)
	}

	// Text only: U6 three minutes away (240 m ≤ 300 m) → full; tram only → tram value.
	l = base()
	l.Description = "Die U6 ist in 3 Gehminuten erreichbar."
	if pt := transitPart(t, p, l); pt.Score != 1 {
		t.Errorf("text U6: %+v", pt)
	}
	l.Description = "Straßenbahnlinie 49 vor der Haustür. Buslinie 48A mit Anbindung an die U3."
	if pt := transitPart(t, p, l); math.Abs(pt.Score-DefaultTransitLines["tram"]) > 1e-9 {
		t.Errorf("text tram: %+v", pt)
	}

	// Custom line values: trams don't matter at all.
	p.Soft.Transit.Lines = map[string]float64{"tram": 0}
	if pt := transitPart(t, p, l); pt.Score != 0 || pt.Unknown {
		t.Errorf("tram disabled: %+v", pt)
	}

	// Far away from everything (Lainzer Tiergarten).
	l = base()
	l.Lat, l.Lon = 48.170, 16.215
	if pt := transitPart(t, p, l); pt.Score != 0 || pt.Unknown {
		t.Errorf("far: %+v", pt)
	}

	bad := &Profile{Soft: Soft{Transit: TransitPref{Weight: 1, Lines: map[string]float64{"13A": 1, "U6": 2}}}}
	if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "13A") || !strings.Contains(err.Error(), "between 0 and 1") {
		t.Errorf("validate: %v", err)
	}
}

func TestTransitLineValue(t *testing.T) {
	tp := TransitPref{Lines: map[string]float64{"U": 0.5, "49": 0.9}}
	for _, c := range []struct {
		line, mode string
		want       float64
	}{{"U6", "U", 1}, {"U1", "U", 0.5}, {"49", "tram", 0.9}, {"D", "tram", 0.35}, {"S45", "S", 0.6}, {"", "U", 0.5}} {
		if got := tp.LineValue(c.line, c.mode); got != c.want {
			t.Errorf("LineValue(%s,%s) = %v, want %v", c.line, c.mode, got, c.want)
		}
	}
}

func TestExcludeGasHeating(t *testing.T) {
	p := &Profile{Hard: Hard{ExcludeGasHeating: true}}
	tests := []struct {
		name, heating, text string
		pass, unverified    bool
	}{
		{"gas field", "Gasheizung", "", false, false},
		{"gas in text", "Etagenheizung", "Beheizt wird mit einer Gastherme.", false, false},
		{"district heating", "Fernwärme", "", true, false},
		{"fuel not stated", "Etagenheizung", "", true, true},
	}
	for _, tt := range tests {
		l := base()
		l.Heating, l.Description = tt.heating, tt.text
		r := p.Evaluate(l, nil)
		if r.Pass != tt.pass || (len(r.Unverified) > 0) != tt.unverified {
			t.Errorf("%s: pass=%v unverified=%v, want pass=%v unverified=%v", tt.name, r.Pass, r.Unverified, tt.pass, tt.unverified)
		}
	}
	p.Hard.StrictUnknown = true
	l := base()
	l.Heating = "Etagenheizung"
	if r := p.Evaluate(l, nil); r.Pass {
		t.Error("strict_unknown: unstated fuel should fail")
	}
}
