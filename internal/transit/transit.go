// Package transit knows Vienna's rail-bound public transport stops (U-Bahn,
// S-Bahn, tram; buses deliberately excluded) and finds the ones near a
// location. It also recognises transit mentions in German listing texts.
//
// stops.csv is generated from OpenStreetMap by ./gen (data © OpenStreetMap
// contributors, ODbL).
package transit

import (
	"bytes"
	_ "embed"
	"encoding/csv"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Kind is a transport mode.
type Kind string

// Supported modes.
const (
	Subway Kind = "U"    // U-Bahn
	Rail   Kind = "S"    // S-Bahn
	Tram   Kind = "tram" // Straßenbahn
)

// KindLabel returns a readable name of a mode.
func KindLabel(k Kind) string {
	switch k {
	case Subway:
		return "U-Bahn"
	case Rail:
		return "S-Bahn"
	case Tram:
		return "tram"
	}
	return string(k)
}

// Stop is one station of one line.
type Stop struct {
	Line     string // U6, S45, 49, D …
	Kind     Kind
	Name     string
	Lat, Lon float64
}

//go:embed stops.csv
var stopsCSV []byte

var (
	once  sync.Once
	stops []Stop
	lines map[string]Kind
)

func load() {
	r := csv.NewReader(bytes.NewReader(stopsCSV))
	r.Comment = '#'
	recs, err := r.ReadAll()
	if err != nil {
		panic("transit: invalid stops.csv: " + err.Error())
	}
	lines = map[string]Kind{}
	for _, rec := range recs[1:] {
		lat, _ := strconv.ParseFloat(rec[3], 64)
		lon, _ := strconv.ParseFloat(rec[4], 64)
		s := Stop{Line: rec[0], Kind: Kind(rec[1]), Name: rec[2], Lat: lat, Lon: lon}
		stops = append(stops, s)
		lines[s.Line] = s.Kind
	}
}

// Stops returns all known stops.
func Stops() []Stop {
	once.Do(load)
	return stops
}

// LineKind returns the mode of a known line ("U6" → Subway, "49" → Tram).
func LineKind(line string) (Kind, bool) {
	once.Do(load)
	k, ok := lines[line]
	return k, ok
}

// Near is a stop with its distance from a location.
type Near struct {
	Stop
	Distance float64 // metres, straight line
}

// Nearest returns the closest stop of every line within maxDist metres,
// sorted by distance.
func Nearest(lat, lon, maxDist float64) []Near {
	best := map[string]Near{}
	for _, s := range Stops() {
		d := Distance(lat, lon, s.Lat, s.Lon)
		if d > maxDist {
			continue
		}
		if b, ok := best[s.Line]; !ok || d < b.Distance {
			best[s.Line] = Near{Stop: s, Distance: d}
		}
	}
	out := make([]Near, 0, len(best))
	for _, n := range best {
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Distance != out[j].Distance {
			return out[i].Distance < out[j].Distance
		}
		return out[i].Line < out[j].Line
	})
	return out
}

// Distance returns the distance in metres between two points (equirectangular
// approximation; accurate to well under 1 % within a city).
func Distance(lat1, lon1, lat2, lon2 float64) float64 {
	const r = 6371000
	x := (lon2 - lon1) * math.Pi / 180 * math.Cos((lat1+lat2)/2*math.Pi/180)
	y := (lat2 - lat1) * math.Pi / 180
	return math.Hypot(x, y) * r
}

// Summary describes the nearest stops compactly, e.g.
// "U6 Gumpendorfer Straße 280 m · 6 Mariahilfer Gürtel 150 m". At most n
// lines are listed; lines at the same station are combined.
func Summary(ns []Near, n int) string {
	type part struct {
		lines []string
		near  Near
	}
	var parts []*part
	byName := map[string]*part{}
	for _, x := range ns {
		key := string(x.Kind) + "|" + x.Name
		if p, ok := byName[key]; ok && x.Name != "" {
			p.lines = append(p.lines, x.Line)
			continue
		}
		if len(parts) == n {
			continue // keep scanning: later lines may join a listed station
		}
		p := &part{lines: []string{x.Line}, near: x}
		byName[key] = p
		parts = append(parts, p)
	}
	out := make([]string, len(parts))
	for i, p := range parts {
		out[i] = strings.Join(p.lines, "/") + " " + p.near.Name + " " + FormatDistance(p.near.Distance)
	}
	return strings.Join(out, " · ")
}

// FormatDistance renders metres rounded to 10 m.
func FormatDistance(m float64) string {
	return strconv.Itoa(int(math.Round(m/10))*10) + " m"
}

// Brief describes a location's rail access for display: the nearest U- or
// S-Bahn stop within 1 km and the nearest tram stop within 500 m, e.g.
// "U6 Gumpendorfer Straße 280 m · 6 Mariahilfer Gürtel 150 m". Without
// coordinates (lat = 0) it lists the lines the text mentions.
func Brief(lat, lon float64, text string) string {
	if lat != 0 && lon != 0 {
		var rail, tram *Near
		ns := Nearest(lat, lon, 1000)
		for i := range ns {
			n := &ns[i]
			switch {
			case n.Kind == Tram && tram == nil && n.Distance <= 500:
				tram = n
			case n.Kind != Tram && rail == nil:
				rail = n
			}
		}
		var parts []string
		for _, n := range []*Near{rail, tram} {
			if n != nil {
				parts = append(parts, n.Line+" "+n.Name+" "+FormatDistance(n.Distance))
			}
		}
		if len(parts) == 0 {
			return "no U/S-Bahn within 1 km"
		}
		return strings.Join(parts, " · ")
	}
	// Text: specific lines per mode ("U6, U3 · tram 5, 12"); a mode named
	// without a line ("Straßenbahn") only shows when no line of it is named.
	byKind := map[Kind][]string{}
	generic := map[Kind]bool{}
	for _, m := range Mentions(text) {
		switch {
		case m.Line == "":
			generic[m.Kind] = true
		case !slices.Contains(byKind[m.Kind], m.Line):
			byKind[m.Kind] = append(byKind[m.Kind], m.Line)
		}
	}
	var parts []string
	for _, k := range []Kind{Subway, Rail, Tram} {
		ls := byKind[k]
		switch {
		case len(ls) > 0 && k == Tram:
			parts = append(parts, "tram "+strings.Join(ls, ", "))
		case len(ls) > 0:
			parts = append(parts, strings.Join(ls, ", "))
		case generic[k]:
			parts = append(parts, KindLabel(k))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, " · ") + " (per description)"
}
