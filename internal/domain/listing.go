// Package domain defines the core types shared across the application.
package domain

import (
	"strings"
	"time"
)

// Tri is a tri-state boolean: a feature can be known present, known absent,
// or simply not mentioned by the listing.
type Tri int8

const (
	Unknown Tri = iota
	Yes
	No
)

// TriOf converts a bool into a known Tri value.
func TriOf(b bool) Tri {
	if b {
		return Yes
	}
	return No
}

func (t Tri) String() string {
	switch t {
	case Yes:
		return "yes"
	case No:
		return "no"
	default:
		return "unknown"
	}
}

// Building types as reported by the portals.
const (
	Altbau = "Altbau"
	Neubau = "Neubau"
)

// Listing is a single apartment offered for sale.
//
// Numeric fields use 0 for "unknown" where 0 is not a meaningful value
// (price, area, rooms, district). Floor and YearBuilt use pointers because
// 0 (ground floor) is meaningful.
type Listing struct {
	ID          int64  `json:"-"`
	Source      string `json:"source"`
	ExternalID  string `json:"external_id"`
	URL         string `json:"url"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	ImageURL    string `json:"image_url,omitempty"`

	Price    float64 `json:"price"`    // EUR
	Area     float64 `json:"area"`     // living area, m²
	Rooms    float64 `json:"rooms"`    // may be fractional (e.g. 2.5)
	District int     `json:"district"` // Vienna postcode, e.g. 1030

	Address string  `json:"address,omitempty"`
	Lat     float64 `json:"lat,omitempty"`
	Lon     float64 `json:"lon,omitempty"`
	// GeoPrecision says where Lat/Lon come from: "portal" (the listing),
	// "address" (geocoded house number) or "street" (geocoded street middle,
	// GeoUncertainty metres either way).
	GeoPrecision   string  `json:"geo_precision,omitempty"`
	GeoUncertainty float64 `json:"geo_uncertainty,omitempty"`

	Floor        *int     `json:"floor,omitempty"`
	YearBuilt    *int     `json:"year_built,omitempty"`
	BuildingType string   `json:"building_type,omitempty"` // Altbau / Neubau
	Condition    string   `json:"condition,omitempty"`
	Heating      string   `json:"heating,omitempty"` // system (Etagenheizung, Fernwärme…), sometimes the fuel
	Fuel         string   `json:"fuel,omitempty"`    // Befeuerungsart (Gas, Öl, Wärmepumpe…), if stated separately
	EnergyClass  string   `json:"energy_class,omitempty"`
	OutdoorTypes []string `json:"outdoor_types,omitempty"` // Balkon, Terrasse, Loggia, Garten…
	OutdoorArea  float64  `json:"outdoor_area,omitempty"`

	OperatingCosts float64 `json:"operating_costs,omitempty"` // monthly Betriebskosten, EUR

	Outdoor        Tri  `json:"outdoor"`
	Elevator       Tri  `json:"elevator"`
	Parking        Tri  `json:"parking"`
	CommissionFree Tri  `json:"commission_free"`
	Rented         Tri  `json:"rented"`    // currently let (vermietet)
	Leasehold      Tri  `json:"leasehold"` // Baurecht
	Project        bool `json:"project"`   // unit in a new-build project

	PublishedAt   time.Time `json:"published_at,omitzero"`
	FirstSeen     time.Time `json:"-"`
	LastSeen      time.Time `json:"-"`
	DetailFetched time.Time `json:"-"`
	Active        bool      `json:"-"`
	GroupID       int64     `json:"-"` // cross-portal duplicate group (0 = none)
	PrevMaxPrice  float64   `json:"-"` // highest price previously seen (for price-drop marker)
}

// PricePerM2 returns the asking price per m², or 0 if unknown.
func (l *Listing) PricePerM2() float64 {
	if l.Price <= 0 || l.Area <= 0 {
		return 0
	}
	return l.Price / l.Area
}

// HasLocation reports whether coordinates are known.
func (l *Listing) HasLocation() bool { return l.Lat != 0 && l.Lon != 0 }

// Key uniquely identifies a listing within its source.
func (l *Listing) Key() string { return l.Source + ":" + l.ExternalID }

// Text returns title and description for keyword matching.
func (l *Listing) Text() string { return l.Title + "\n" + l.Description }

// PriceDrop reports how much the price fell compared to its previous maximum.
func (l *Listing) PriceDrop() float64 {
	if l.PrevMaxPrice > l.Price && l.Price > 0 {
		return l.PrevMaxPrice - l.Price
	}
	return 0
}

// HasOutdoorType reports whether a given outdoor type (case-insensitive) is listed.
func (l *Listing) HasOutdoorType(t string) bool {
	for _, o := range l.OutdoorTypes {
		if strings.EqualFold(o, t) {
			return true
		}
	}
	return false
}

// AddOutdoorType adds an outdoor type if not already present and marks Outdoor as Yes.
func (l *Listing) AddOutdoorType(t string) {
	if !l.HasOutdoorType(t) {
		l.OutdoorTypes = append(l.OutdoorTypes, t)
	}
	l.Outdoor = Yes
}

// Merge copies known values from o (usually detail-page data) over unknown or
// less precise values in l.
func (l *Listing) Merge(o *Listing) {
	str := func(dst *string, src string) {
		if src != "" {
			*dst = src
		}
	}
	num := func(dst *float64, src float64) {
		if src > 0 {
			*dst = src
		}
	}
	tri := func(dst *Tri, src Tri) {
		if src != Unknown {
			*dst = src
		}
	}
	str(&l.Title, o.Title)
	str(&l.Description, o.Description)
	str(&l.URL, o.URL)
	str(&l.ImageURL, o.ImageURL)
	str(&l.Address, o.Address)
	str(&l.BuildingType, o.BuildingType)
	str(&l.Condition, o.Condition)
	str(&l.Heating, o.Heating)
	str(&l.Fuel, o.Fuel)
	str(&l.EnergyClass, o.EnergyClass)
	num(&l.Price, o.Price)
	num(&l.Area, o.Area)
	num(&l.Rooms, o.Rooms)
	if o.Lat > 0 && o.Lon > 0 {
		l.Lat, l.Lon = o.Lat, o.Lon
		l.GeoPrecision, l.GeoUncertainty = o.GeoPrecision, o.GeoUncertainty
		if l.GeoPrecision == "" {
			l.GeoPrecision = "portal"
		}
	}
	num(&l.OutdoorArea, o.OutdoorArea)
	num(&l.OperatingCosts, o.OperatingCosts)
	if o.District != 0 {
		l.District = o.District
	}
	if o.Floor != nil {
		l.Floor = o.Floor
	}
	if o.YearBuilt != nil {
		l.YearBuilt = o.YearBuilt
	}
	for _, t := range o.OutdoorTypes {
		l.AddOutdoorType(t)
	}
	tri(&l.Outdoor, o.Outdoor)
	tri(&l.Elevator, o.Elevator)
	tri(&l.Parking, o.Parking)
	tri(&l.CommissionFree, o.CommissionFree)
	tri(&l.Rented, o.Rented)
	tri(&l.Leasehold, o.Leasehold)
	l.Project = l.Project || o.Project
	if !o.PublishedAt.IsZero() {
		l.PublishedAt = o.PublishedAt
	}
}
