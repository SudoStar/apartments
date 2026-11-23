// Package market computes €/m² baselines per Vienna district from observed
// asking prices and compares individual listings against them.
package market

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"apartments/internal/domain"
)

// Plausibility bounds for €/m² in Vienna; values outside are data errors
// (wrong area, price per unit of a project, parking spaces, …).
const (
	minPlausiblePPM2 = 1500
	maxPlausiblePPM2 = 30000
)

// Config controls how baselines are built.
type Config struct {
	Window    time.Duration // only listings seen within this window count
	MinSample int           // minimum listings for a fine-grained segment
	Threshold float64       // ±% within which a listing is "at market"
}

// DefaultConfig returns sensible defaults.
func DefaultConfig() Config {
	return Config{Window: 90 * 24 * time.Hour, MinSample: 8, Threshold: 10}
}

// Comparison describes a listing's price relative to its market segment.
type Comparison struct {
	OK           bool
	PricePerM2   float64
	Median       float64
	N            int
	Scope        string  // the segment used, e.g. "1030 · 50–80 m² · Altbau"
	DeviationPct float64 // (ppm2 - median) / median * 100
	Percentile   float64 // share of comparables that are cheaper per m², 0..100

	RefMedian       float64 // external reference €/m² (0 if none)
	RefDeviationPct float64

	threshold float64
}

// Dev returns the deviation as a pointer (nil if no baseline), for scoring.
func (c Comparison) Dev() *float64 {
	if !c.OK {
		return nil
	}
	d := c.DeviationPct
	return &d
}

// Class returns "below", "at", "above" or "" (no baseline).
func (c Comparison) Class() string {
	switch {
	case !c.OK:
		return ""
	case c.DeviationPct <= -c.threshold:
		return "below"
	case c.DeviationPct >= c.threshold:
		return "above"
	default:
		return "at"
	}
}

// Index holds the sorted €/m² samples per segment.
type Index struct {
	cfg     Config
	samples map[string][]float64
	ref     map[int]float64
	BuiltAt time.Time
}

// Bucket classifies living area into size classes, since €/m² differs
// noticeably between small and large flats.
func Bucket(area float64) string {
	switch {
	case area <= 0:
		return ""
	case area < 50:
		return "<50 m²"
	case area < 80:
		return "50–80 m²"
	default:
		return "≥80 m²"
	}
}

type segment struct {
	district      int
	bucket, btype string
}

func (s segment) key() string { return fmt.Sprintf("%d|%s|%s", s.district, s.bucket, s.btype) }

func (s segment) label() string {
	if s.district == 0 {
		return "Vienna"
	}
	parts := []string{domain.DistrictLabel(s.district)}
	if s.bucket != "" {
		parts = append(parts, s.bucket)
	}
	if s.btype != "" {
		parts = append(parts, s.btype)
	}
	return strings.Join(parts, " · ")
}

// segments returns the candidate segments for a listing, most specific first.
func segments(l *domain.Listing) []segment {
	d := domain.NormalizePostcode(l.District)
	b := Bucket(l.Area)
	var out []segment
	if d != 0 {
		if b != "" && l.BuildingType != "" {
			out = append(out, segment{d, b, l.BuildingType})
		}
		if b != "" {
			out = append(out, segment{d, b, ""})
		}
		out = append(out, segment{d, "", ""})
	}
	return append(out, segment{})
}

// Usable reports whether a listing may contribute to the baseline.
// Units of new-build projects are excluded: they carry a premium and often
// come in dozens per project, which would skew district medians. The
// baseline therefore reflects resale asking prices; project units are still
// compared against it.
func Usable(l *domain.Listing) bool {
	p := l.PricePerM2()
	return !l.Project && p >= minPlausiblePPM2 && p <= maxPlausiblePPM2 && l.Area >= 15
}

// Build creates an index from listings. Only one listing per duplicate group
// is counted so the same flat on two portals doesn't weigh double.
func Build(listings []*domain.Listing, cfg Config, now time.Time, ref map[int]float64) *Index {
	if cfg.MinSample <= 0 {
		cfg.MinSample = 1
	}
	ix := &Index{cfg: cfg, samples: map[string][]float64{}, ref: ref, BuiltAt: now}
	seenGroup := map[int64]bool{}
	for _, l := range listings {
		if !Usable(l) {
			continue
		}
		if cfg.Window > 0 && !l.LastSeen.IsZero() && now.Sub(l.LastSeen) > cfg.Window {
			continue
		}
		if l.GroupID != 0 {
			if seenGroup[l.GroupID] {
				continue
			}
			seenGroup[l.GroupID] = true
		}
		ppm2 := l.PricePerM2()
		for _, s := range segments(l) {
			ix.samples[s.key()] = append(ix.samples[s.key()], ppm2)
		}
	}
	for _, v := range ix.samples {
		slices.Sort(v)
	}
	return ix
}

// Compare locates the listing within the most specific segment that has
// enough samples.
func (ix *Index) Compare(l *domain.Listing) Comparison {
	c := Comparison{PricePerM2: l.PricePerM2(), threshold: ix.cfg.Threshold}
	if c.PricePerM2 <= 0 {
		return c
	}
	if r := ix.ref[domain.NormalizePostcode(l.District)]; r > 0 {
		c.RefMedian = r
		c.RefDeviationPct = (c.PricePerM2 - r) / r * 100
	}
	for _, s := range segments(l) {
		v := ix.samples[s.key()]
		if len(v) < ix.cfg.MinSample {
			continue
		}
		c.OK = true
		c.N = len(v)
		c.Scope = s.label()
		c.Median = Median(v)
		c.DeviationPct = (c.PricePerM2 - c.Median) / c.Median * 100
		below, _ := slices.BinarySearch(v, c.PricePerM2)
		c.Percentile = float64(below) / float64(len(v)) * 100
		return c
	}
	return c
}

// Histogram returns the samples of the segment Compare would use, for plotting.
func (ix *Index) Histogram(l *domain.Listing) []float64 {
	for _, s := range segments(l) {
		if v := ix.samples[s.key()]; len(v) >= ix.cfg.MinSample {
			return v
		}
	}
	return nil
}

// DistrictStat summarizes one district.
type DistrictStat struct {
	District domain.District
	N        int
	Median   float64
	P25, P75 float64
	Ref      float64
	ByBucket map[string]float64 // median per size bucket (only if enough samples)
}

// Districts returns statistics for all districts with samples.
func (ix *Index) Districts() []DistrictStat {
	var out []DistrictStat
	for _, d := range domain.Districts {
		v := ix.samples[segment{district: d.Postcode}.key()]
		st := DistrictStat{District: d, N: len(v), Ref: ix.ref[d.Postcode], ByBucket: map[string]float64{}}
		if len(v) > 0 {
			st.Median = Median(v)
			st.P25 = quantile(v, 0.25)
			st.P75 = quantile(v, 0.75)
		}
		for _, b := range []string{"<50 m²", "50–80 m²", "≥80 m²"} {
			if bv := ix.samples[segment{d.Postcode, b, ""}.key()]; len(bv) >= ix.cfg.MinSample {
				st.ByBucket[b] = Median(bv)
			}
		}
		if st.N > 0 || st.Ref > 0 {
			out = append(out, st)
		}
	}
	return out
}

// City returns the Vienna-wide median and sample size.
func (ix *Index) City() (median float64, n int) {
	v := ix.samples[segment{}.key()]
	return Median(v), len(v)
}

// Median of sorted values (0 for empty input).
func Median(sorted []float64) float64 { return quantile(sorted, 0.5) }

func quantile(sorted []float64, q float64) float64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	pos := q * float64(n-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	return sorted[lo] + (sorted[hi]-sorted[lo])*(pos-float64(lo))
}

// LoadReference reads "postcode,eur_per_m2" rows from a CSV file.
// Lines starting with '#' are comments; a missing file yields an empty map.
func LoadReference(path string) (map[int]float64, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[int]float64{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return ParseReference(f)
}

// ParseReference parses the reference CSV format (see LoadReference).
func ParseReference(r io.Reader) (map[int]float64, error) {
	cr := csv.NewReader(r)
	cr.Comment = '#'
	cr.FieldsPerRecord = -1
	cr.TrimLeadingSpace = true
	out := map[int]float64{}
	for line := 1; ; line++ {
		rec, err := cr.Read()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		if len(rec) < 2 {
			continue
		}
		pc, err1 := strconv.Atoi(strings.TrimSpace(rec[0]))
		v, err2 := strconv.ParseFloat(strings.TrimSpace(rec[1]), 64)
		if err1 != nil || err2 != nil {
			if line == 1 {
				continue // header
			}
			return nil, fmt.Errorf("reference prices line %d: invalid row %q", line, rec)
		}
		out[domain.NormalizePostcode(pc)] = v
	}
}
