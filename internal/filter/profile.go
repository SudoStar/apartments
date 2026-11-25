// Package filter implements hard filters (strict exclusion) and soft,
// tolerance-based scoring of listings against a search profile.
package filter

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"apartments/internal/domain"
	"apartments/internal/transit"
)

// Profile is a named set of hard and soft criteria.
type Profile struct {
	Name string `yaml:"-" json:"-"`
	Hard Hard   `yaml:"hard" json:"hard"`
	Soft Soft   `yaml:"soft" json:"soft"`
}

// Hard criteria exclude a listing when violated. A criterion whose value is
// unknown for a listing does not exclude it (unless StrictUnknown is set);
// instead the listing is flagged as "unverified" for that criterion.
type Hard struct {
	Districts        []int    `yaml:"districts,omitempty" json:"districts,omitempty"` // postcodes; empty = all
	PriceMin         float64  `yaml:"price_min,omitempty" json:"price_min,omitempty"`
	PriceMax         float64  `yaml:"price_max,omitempty" json:"price_max,omitempty"`
	AreaMin          float64  `yaml:"area_min,omitempty" json:"area_min,omitempty"`
	AreaMax          float64  `yaml:"area_max,omitempty" json:"area_max,omitempty"`
	RoomsMin         float64  `yaml:"rooms_min,omitempty" json:"rooms_min,omitempty"`
	RoomsMax         float64  `yaml:"rooms_max,omitempty" json:"rooms_max,omitempty"`
	PricePerM2Max    float64  `yaml:"price_per_m2_max,omitempty" json:"price_per_m2_max,omitempty"`
	FloorMin         *int     `yaml:"floor_min,omitempty" json:"floor_min,omitempty"`
	BuildingTypes    []string `yaml:"building_types,omitempty" json:"building_types,omitempty"` // Altbau, Neubau
	RequireOutdoor   bool     `yaml:"require_outdoor,omitempty" json:"require_outdoor,omitempty"`
	RequireElevator  bool     `yaml:"require_elevator,omitempty" json:"require_elevator,omitempty"`
	ExcludeRented    bool     `yaml:"exclude_rented,omitempty" json:"exclude_rented,omitempty"`
	ExcludeLeasehold bool     `yaml:"exclude_leasehold,omitempty" json:"exclude_leasehold,omitempty"`
	ExcludeProjects  bool     `yaml:"exclude_projects,omitempty" json:"exclude_projects,omitempty"`
	// ExcludeGasHeating drops listings heated with gas (Gastherme,
	// Gas-Etagenheizung, …). Listings that don't name the fuel are unverified.
	ExcludeGasHeating bool     `yaml:"exclude_gas_heating,omitempty" json:"exclude_gas_heating,omitempty"`
	ExcludeKeywords   []string `yaml:"exclude_keywords,omitempty" json:"exclude_keywords,omitempty"`
	// StrictUnknown excludes listings whose value for a hard criterion is unknown.
	StrictUnknown bool `yaml:"strict_unknown,omitempty" json:"strict_unknown,omitempty"`
}

// Range is a soft numeric criterion. Values inside [Min, Max] score 1.
// Outside, the score falls linearly to 0 over the tolerance band. The band
// is Tolerance (absolute units) or TolerancePct (percent of the violated
// bound); with neither set, any value outside the range scores 0.
// A zero Min or Max means that side is open.
type Range struct {
	Min          float64 `yaml:"min,omitempty" json:"min,omitempty"`
	Max          float64 `yaml:"max,omitempty" json:"max,omitempty"`
	Tolerance    float64 `yaml:"tolerance,omitempty" json:"tolerance,omitempty"`
	TolerancePct float64 `yaml:"tolerance_pct,omitempty" json:"tolerance_pct,omitempty"`
	Weight       float64 `yaml:"weight,omitempty" json:"weight,omitempty"`
}

// Pref is a soft yes/no criterion. By default the feature is wanted;
// set Avoid to prefer its absence.
type Pref struct {
	Weight float64 `yaml:"weight,omitempty" json:"weight,omitempty"`
	Avoid  bool    `yaml:"avoid,omitempty" json:"avoid,omitempty"`
}

// ElevatorPref is a Pref that is automatically satisfied for low floors.
type ElevatorPref struct {
	Pref `yaml:",inline"`
	// NotNeededUpToFloor: on this floor or below, a missing elevator is fine.
	NotNeededUpToFloor *int `yaml:"not_needed_up_to_floor,omitempty" json:"not_needed_up_to_floor,omitempty"`
}

// BuildingTypePref prefers Altbau or Neubau.
type BuildingTypePref struct {
	Prefer string  `yaml:"prefer,omitempty" json:"prefer,omitempty"`
	Weight float64 `yaml:"weight,omitempty" json:"weight,omitempty"`
}

// MarketPref rewards listings priced below the local market median.
// The deviation (in percent) maps linearly from Best (score 1) to Worst (score 0).
type MarketPref struct {
	Weight float64 `yaml:"weight,omitempty" json:"weight,omitempty"`
	Best   float64 `yaml:"best,omitempty" json:"best,omitempty"`   // default -15
	Worst  float64 `yaml:"worst,omitempty" json:"worst,omitempty"` // default +15
}

// KeywordPref scores 1 when any of the words occurs in the text (or 0 when Avoid).
type KeywordPref struct {
	Label  string   `yaml:"label,omitempty" json:"label,omitempty"`
	Words  []string `yaml:"words" json:"words"`
	Weight float64  `yaml:"weight,omitempty" json:"weight,omitempty"`
	Avoid  bool     `yaml:"avoid,omitempty" json:"avoid,omitempty"`
}

// TransitPref rewards closeness to rail-bound public transport (U-Bahn,
// S-Bahn, tram; buses don't count). Each line has a value 0..1 (Lines); a
// stop within FullWithin metres earns the line's full value, falling
// linearly to 0 at MaxDistance. The best line counts.
//
// Location comes from the listing's coordinates (portal or geocoded
// address); without them, lines the description mentions are used ("U6 in
// 3 Gehminuten"), assuming 500 m when no distance is given.
type TransitPref struct {
	Weight      float64            `yaml:"weight,omitempty" json:"weight,omitempty"`
	FullWithin  float64            `yaml:"full_within,omitempty" json:"full_within,omitempty"`   // m, default 300
	MaxDistance float64            `yaml:"max_distance,omitempty" json:"max_distance,omitempty"` // m, default 1000
	Lines       map[string]float64 `yaml:"lines,omitempty" json:"lines,omitempty"`               // line or mode (U, S, tram) → 0..1
}

// DefaultTransitLines ranks U6, U4 and U3 highest, then the other U-Bahn
// lines, then S-Bahn, then trams. Keys are lines or modes (U, S, tram).
var DefaultTransitLines = map[string]float64{"U6": 1, "U4": 1, "U3": 1, "U": 0.8, "S": 0.6, "tram": 0.35}

// Defaults for TransitPref distances (metres, straight line).
const (
	DefaultTransitFullWithin  = 300
	DefaultTransitMaxDistance = 1000
)

// LineValue returns the value of a line. A line's own entry (in Lines, then
// in DefaultTransitLines) beats its mode's entry (same order).
func (t TransitPref) LineValue(line, mode string) float64 {
	for _, key := range []string{line, mode} {
		if key == "" {
			continue
		}
		for _, m := range []map[string]float64{t.Lines, DefaultTransitLines} {
			if v, ok := m[key]; ok {
				return v
			}
		}
	}
	return 0
}

// Distances returns FullWithin and MaxDistance with defaults applied.
func (t TransitPref) Distances() (full, maxD float64) {
	full, maxD = t.FullWithin, t.MaxDistance
	if maxD <= 0 {
		maxD = DefaultTransitMaxDistance
	}
	if full <= 0 {
		full = min(DefaultTransitFullWithin, maxD)
	}
	return full, maxD
}

// Soft criteria contribute to a weighted score; a weight of 0 disables one.
type Soft struct {
	Price               Range            `yaml:"price,omitempty" json:"price,omitzero"`
	Area                Range            `yaml:"area,omitempty" json:"area,omitzero"`
	Rooms               Range            `yaml:"rooms,omitempty" json:"rooms,omitzero"`
	Floor               Range            `yaml:"floor,omitempty" json:"floor,omitzero"`
	PricePerM2          Range            `yaml:"price_per_m2,omitempty" json:"price_per_m2,omitzero"`
	OperatingCostsPerM2 Range            `yaml:"operating_costs_per_m2,omitempty" json:"operating_costs_per_m2,omitzero"`
	YearBuilt           Range            `yaml:"year_built,omitempty" json:"year_built,omitzero"`
	Outdoor             Pref             `yaml:"outdoor,omitempty" json:"outdoor,omitzero"`
	Elevator            ElevatorPref     `yaml:"elevator,omitempty" json:"elevator,omitzero"`
	Parking             Pref             `yaml:"parking,omitempty" json:"parking,omitzero"`
	CommissionFree      Pref             `yaml:"commission_free,omitempty" json:"commission_free,omitzero"`
	BuildingType        BuildingTypePref `yaml:"building_type,omitempty" json:"building_type,omitzero"`
	BelowMarket         MarketPref       `yaml:"below_market,omitempty" json:"below_market,omitzero"`
	Transit             TransitPref      `yaml:"transit,omitempty" json:"transit,omitzero"`
	Keywords            []KeywordPref    `yaml:"keywords,omitempty" json:"keywords,omitempty"`
}

// Validate checks the profile for contradictory or invalid values.
func (p *Profile) Validate() error {
	var errs []error
	h := p.Hard
	for _, d := range h.Districts {
		if _, ok := domain.DistrictByPostcode(d); !ok || d%10 != 0 {
			errs = append(errs, fmt.Errorf("hard.districts: %d is not a Vienna district postcode (1010…1230)", d))
		}
	}
	minMax := func(name string, lo, hi float64) {
		if lo < 0 || hi < 0 {
			errs = append(errs, fmt.Errorf("%s: negative value", name))
		}
		if lo > 0 && hi > 0 && lo > hi {
			errs = append(errs, fmt.Errorf("%s: min (%g) > max (%g)", name, lo, hi))
		}
	}
	minMax("hard.price", h.PriceMin, h.PriceMax)
	minMax("hard.area", h.AreaMin, h.AreaMax)
	minMax("hard.rooms", h.RoomsMin, h.RoomsMax)
	for _, bt := range h.BuildingTypes {
		if bt != domain.Altbau && bt != domain.Neubau {
			errs = append(errs, fmt.Errorf("hard.building_types: %q must be Altbau or Neubau", bt))
		}
	}
	s := p.Soft
	for name, r := range map[string]Range{
		"price": s.Price, "area": s.Area, "rooms": s.Rooms, "floor": s.Floor,
		"price_per_m2": s.PricePerM2, "operating_costs_per_m2": s.OperatingCostsPerM2, "year_built": s.YearBuilt,
	} {
		minMax("soft."+name, r.Min, r.Max)
		if r.Weight < 0 || r.Tolerance < 0 || r.TolerancePct < 0 {
			errs = append(errs, fmt.Errorf("soft.%s: weight and tolerance must be ≥ 0", name))
		}
		if r.Weight > 0 && r.Min == 0 && r.Max == 0 {
			errs = append(errs, fmt.Errorf("soft.%s: has a weight but neither min nor max", name))
		}
	}
	if bt := s.BuildingType.Prefer; bt != "" && bt != domain.Altbau && bt != domain.Neubau {
		errs = append(errs, fmt.Errorf("soft.building_type.prefer: %q must be Altbau or Neubau", bt))
	}
	if m := s.BelowMarket; m.Best != 0 && m.Worst != 0 && m.Best >= m.Worst {
		errs = append(errs, errors.New("soft.below_market: best must be lower than worst"))
	}
	if t := s.Transit; t.Weight < 0 || t.FullWithin < 0 || t.MaxDistance < 0 {
		errs = append(errs, errors.New("soft.transit: weight and distances must be ≥ 0"))
	} else if full, maxD := t.Distances(); full > maxD {
		errs = append(errs, fmt.Errorf("soft.transit: full_within (%g) > max_distance (%g)", full, maxD))
	}
	for k, v := range s.Transit.Lines {
		if v < 0 || v > 1 {
			errs = append(errs, fmt.Errorf("soft.transit.lines.%s: value must be between 0 and 1", k))
		}
		if _, ok := transit.LineKind(k); !ok && k != string(transit.Subway) && k != string(transit.Rail) && k != string(transit.Tram) {
			errs = append(errs, fmt.Errorf("soft.transit.lines: unknown line %q (use e.g. U6, S45, 49, or U / S / tram)", k))
		}
	}
	for i, k := range s.Keywords {
		if len(k.Words) == 0 {
			errs = append(errs, fmt.Errorf("soft.keywords[%d]: no words", i))
		}
	}
	return errors.Join(errs...)
}

// WantsDistrict reports whether the hard district filter admits pc.
func (h *Hard) WantsDistrict(pc int) bool {
	return len(h.Districts) == 0 || slices.Contains(h.Districts, domain.NormalizePostcode(pc))
}

// DistrictLabels returns readable district names for display.
func (h *Hard) DistrictLabels() string {
	if len(h.Districts) == 0 {
		return "all districts"
	}
	parts := make([]string, len(h.Districts))
	for i, d := range h.Districts {
		parts[i] = domain.DistrictLabel(d)
	}
	return strings.Join(parts, ", ")
}
