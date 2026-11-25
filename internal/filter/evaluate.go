package filter

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"apartments/internal/domain"
	"apartments/internal/extract"
	"apartments/internal/transit"
)

// unknownScore is assigned to a soft criterion whose value is unknown:
// neutral, neither rewarding nor punishing missing data.
const unknownScore = 0.5

// Part is one soft criterion's contribution to the total score.
type Part struct {
	Name    string
	Score   float64 // 0..1
	Weight  float64
	Unknown bool
	Note    string
}

// Result is the outcome of evaluating a listing against a profile.
type Result struct {
	Pass       bool
	Failed     []string // violated hard criteria (human readable)
	Unverified []string // hard criteria that could not be checked (unknown value)
	Score      float64  // 0..100 weighted soft score
	Parts      []Part
}

// Evaluate checks hard criteria and computes the soft score. marketDev is the
// listing's deviation from the market median in percent (nil if unknown).
func (p *Profile) Evaluate(l *domain.Listing, marketDev *float64) Result {
	var r Result
	p.checkHard(l, &r)
	r.Pass = len(r.Failed) == 0
	p.score(l, marketDev, &r)
	return r
}

func (p *Profile) checkHard(l *domain.Listing, r *Result) {
	h := &p.Hard
	fail := func(format string, a ...any) { r.Failed = append(r.Failed, fmt.Sprintf(format, a...)) }
	unknown := func(what string) {
		if h.StrictUnknown {
			fail("%s unknown", what)
		} else {
			r.Unverified = append(r.Unverified, what)
		}
	}
	bounds := func(what string, v, lo, hi float64, unit string) {
		if lo <= 0 && hi <= 0 {
			return
		}
		switch {
		case v <= 0:
			unknown(what)
		case lo > 0 && v < lo:
			fail("%s %s < %s", what, fmtNum(v, unit), fmtNum(lo, unit))
		case hi > 0 && v > hi:
			fail("%s %s > %s", what, fmtNum(v, unit), fmtNum(hi, unit))
		}
	}

	if len(h.Districts) > 0 {
		if l.District == 0 {
			unknown("district")
		} else if !h.WantsDistrict(l.District) {
			fail("district %s not wanted", domain.DistrictLabel(l.District))
		}
	}
	bounds("price", l.Price, h.PriceMin, h.PriceMax, "€")
	bounds("area", l.Area, h.AreaMin, h.AreaMax, "m²")
	bounds("rooms", l.Rooms, h.RoomsMin, h.RoomsMax, "")
	bounds("€/m²", l.PricePerM2(), 0, h.PricePerM2Max, "€")

	if h.FloorMin != nil {
		if l.Floor == nil {
			unknown("floor")
		} else if *l.Floor < *h.FloorMin {
			fail("floor %d < %d", *l.Floor, *h.FloorMin)
		}
	}
	if len(h.BuildingTypes) > 0 {
		if l.BuildingType == "" {
			unknown("building type")
		} else if !slices.Contains(h.BuildingTypes, l.BuildingType) {
			fail("%s not wanted", l.BuildingType)
		}
	}
	tri := func(enabled bool, v domain.Tri, bad domain.Tri, what, failMsg string) {
		if !enabled {
			return
		}
		switch v {
		case domain.Unknown:
			unknown(what)
		case bad:
			fail("%s", failMsg)
		}
	}
	tri(h.RequireOutdoor, l.Outdoor, domain.No, "outdoor space", "no outdoor space")
	tri(h.RequireElevator, l.Elevator, domain.No, "elevator", "no elevator")
	// Rented/leasehold are rarely stated as "not rented", so unknown is the
	// normal case; don't flag it as unverified to avoid noise.
	if h.ExcludeRented && l.Rented == domain.Yes {
		fail("currently rented out")
	}
	if h.ExcludeLeasehold && l.Leasehold == domain.Yes {
		fail("leasehold (Baurecht)")
	}
	if h.ExcludeGasHeating {
		tri(true, extract.GasHeating(l), domain.Yes, "heating fuel", "gas heating")
	}
	if h.ExcludeProjects && l.Project {
		fail("new-build project unit")
	}
	if k := extract.ContainsAny(l.Text(), h.ExcludeKeywords); k != "" {
		fail("contains %q", k)
	}
}

func (p *Profile) score(l *domain.Listing, marketDev *float64, r *Result) {
	s := &p.Soft
	add := func(name string, weight, score float64, unknown bool, note string) {
		if weight <= 0 {
			return
		}
		if unknown {
			score = unknownScore
		}
		r.Parts = append(r.Parts, Part{Name: name, Score: score, Weight: weight, Unknown: unknown, Note: note})
	}
	rng := func(name string, rg Range, v float64, known bool, unit string) {
		if rg.Weight <= 0 {
			return
		}
		if !known {
			add(name, rg.Weight, 0, true, "unknown")
			return
		}
		add(name, rg.Weight, rg.Score(v), false, fmtNum(v, unit))
	}

	rng("price", s.Price, l.Price, l.Price > 0, "€")
	rng("area", s.Area, l.Area, l.Area > 0, "m²")
	rng("rooms", s.Rooms, l.Rooms, l.Rooms > 0, "")
	rng("€/m²", s.PricePerM2, l.PricePerM2(), l.PricePerM2() > 0, "€")
	if l.Floor != nil {
		rng("floor", s.Floor, float64(*l.Floor), true, "")
	} else {
		rng("floor", s.Floor, 0, false, "")
	}
	if l.YearBuilt != nil {
		rng("year built", s.YearBuilt, float64(*l.YearBuilt), true, "")
	} else {
		rng("year built", s.YearBuilt, 0, false, "")
	}
	opKnown := l.OperatingCosts > 0 && l.Area > 0
	opPerM2 := 0.0
	if opKnown {
		opPerM2 = l.OperatingCosts / l.Area
	}
	rng("Betriebskosten/m²", s.OperatingCostsPerM2, opPerM2, opKnown, "€")

	pref := func(name string, pf Pref, v domain.Tri) {
		if pf.Weight <= 0 {
			return
		}
		switch v {
		case domain.Unknown:
			add(name, pf.Weight, 0, true, "unknown")
		case domain.Yes:
			add(name, pf.Weight, b2f(!pf.Avoid), false, "yes")
		default:
			add(name, pf.Weight, b2f(pf.Avoid), false, "no")
		}
	}
	pref("outdoor", s.Outdoor, l.Outdoor)
	if n := len(r.Parts); n > 0 && r.Parts[n-1].Name == "outdoor" && len(l.OutdoorTypes) > 0 {
		r.Parts[n-1].Note = strings.Join(l.OutdoorTypes, ", ")
	}

	if e := s.Elevator; e.Weight > 0 {
		if l.Elevator != domain.Yes && e.NotNeededUpToFloor != nil && l.Floor != nil && *l.Floor <= *e.NotNeededUpToFloor {
			add("elevator", e.Weight, 1, false, fmt.Sprintf("not needed on floor %d", *l.Floor))
		} else {
			pref("elevator", e.Pref, l.Elevator)
		}
	}
	pref("parking", s.Parking, l.Parking)
	pref("commission-free", s.CommissionFree, l.CommissionFree)

	if bt := s.BuildingType; bt.Weight > 0 && bt.Prefer != "" {
		if l.BuildingType == "" {
			add("building type", bt.Weight, 0, true, "unknown")
		} else {
			add("building type", bt.Weight, b2f(l.BuildingType == bt.Prefer), false, l.BuildingType)
		}
	}

	if m := s.BelowMarket; m.Weight > 0 {
		if marketDev == nil {
			add("vs. market", m.Weight, 0, true, "no baseline")
		} else {
			best, worst := m.Best, m.Worst
			if best == 0 && worst == 0 {
				best, worst = -15, 15
			}
			sc := clamp01((worst - *marketDev) / (worst - best))
			add("vs. market", m.Weight, sc, false, fmt.Sprintf("%+.0f%%", *marketDev))
		}
	}

	if t := s.Transit; t.Weight > 0 {
		sc, note, known := t.score(l)
		add("public transport", t.Weight, sc, !known, note)
	}

	text := l.Text()
	for _, k := range s.Keywords {
		label := k.Label
		if label == "" {
			label = strings.Join(k.Words, "/")
		}
		hit := extract.ContainsAny(text, k.Words)
		note := "not mentioned"
		if hit != "" {
			note = "mentions " + hit
		}
		add(label, k.Weight, b2f((hit != "") != k.Avoid), false, note)
	}

	var sum, wsum float64
	for _, pt := range r.Parts {
		sum += pt.Score * pt.Weight
		wsum += pt.Weight
	}
	if wsum > 0 {
		r.Score = math.Round(sum/wsum*1000) / 10
	} else {
		r.Score = 100
	}
}

// score rates transit access. Coordinates from the portal or a geocoded
// house number are authoritative; a street-level location is combined with
// what the text says (best of both); without coordinates only the text counts.
func (t TransitPref) score(l *domain.Listing) (score float64, note string, known bool) {
	full, maxD := t.Distances()
	factor := func(d float64) float64 {
		if d <= full {
			return 1
		}
		return clamp01(1 - (d-full)/(maxD-full))
	}
	best, bestNote := -1.0, ""
	consider := func(v float64, note string) {
		if v > best {
			best, bestNote = v, note
		}
	}
	if l.HasLocation() {
		near := transit.Nearest(l.Lat, l.Lon, maxD)
		for _, n := range near {
			consider(t.LineValue(n.Line, string(n.Kind))*factor(n.Distance), n.Line+" "+n.Name+" "+transit.FormatDistance(n.Distance))
		}
		if best < 0 {
			consider(0, "no U/S-Bahn or tram within "+transit.FormatDistance(maxD))
		}
		if l.GeoPrecision == "street" {
			bestNote += " (street middle)"
		}
		if l.GeoPrecision != "street" {
			return best, bestNote, true
		}
	}
	for _, m := range transit.Mentions(l.Text()) {
		what := m.Line
		if what == "" {
			what = transit.KindLabel(m.Kind)
		}
		dist := "nearby"
		if !m.Assumed {
			dist = "~" + transit.FormatDistance(m.Distance)
		}
		consider(t.LineValue(m.Line, string(m.Kind))*factor(m.Distance), what+" "+dist+" (per description)")
	}
	if best < 0 {
		return 0, "location unknown", false
	}
	return best, bestNote, true
}

// Score maps v onto 0..1 according to the range and its tolerance band.
func (rg Range) Score(v float64) float64 {
	switch {
	case rg.Min > 0 && v < rg.Min:
		return falloff(rg.Min-v, rg.tolerance(rg.Min))
	case rg.Max > 0 && v > rg.Max:
		return falloff(v-rg.Max, rg.tolerance(rg.Max))
	default:
		return 1
	}
}

func (rg Range) tolerance(bound float64) float64 {
	if rg.Tolerance > 0 {
		return rg.Tolerance
	}
	return bound * rg.TolerancePct / 100
}

func falloff(dist, tol float64) float64 {
	if tol <= 0 {
		return 0
	}
	return clamp01(1 - dist/tol)
}

func clamp01(f float64) float64 { return math.Max(0, math.Min(1, f)) }

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

func fmtNum(v float64, unit string) string {
	switch unit {
	case "€":
		return "€ " + FormatThousands(v)
	case "":
		return trimFloat(v)
	default:
		return trimFloat(v) + " " + unit
	}
}

func trimFloat(v float64) string {
	if v == math.Trunc(v) {
		return fmt.Sprintf("%.0f", v)
	}
	return strings.TrimRight(fmt.Sprintf("%.2f", v), "0")
}

// FormatThousands formats v with German thousands separators: 452500 → "452.500".
func FormatThousands(v float64) string {
	s := fmt.Sprintf("%.0f", math.Round(v))
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte('.')
		}
		b.WriteRune(c)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}
