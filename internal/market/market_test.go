package market

import (
	"math"
	"strings"
	"testing"
	"time"

	"apartments/internal/domain"
)

func mk(district int, area, ppm2 float64, bt string) *domain.Listing {
	return &domain.Listing{District: district, Area: area, Price: area * ppm2, BuildingType: bt, LastSeen: time.Now()}
}

func TestCompareUsesSpecificSegmentWithFallback(t *testing.T) {
	var ls []*domain.Listing
	for i := range 10 {
		ls = append(ls, mk(1030, 60, 6000+float64(i)*100, domain.Altbau)) // 6000..6900, median 6450
	}
	for i := range 3 {
		ls = append(ls, mk(1030, 100, 9000+float64(i)*100, domain.Neubau)) // too few for own segment
	}
	ix := Build(ls, Config{MinSample: 8, Threshold: 10}, time.Now(), nil)

	c := ix.Compare(mk(1030, 65, 5805, domain.Altbau))
	if !c.OK || c.N != 10 || !strings.Contains(c.Scope, "Altbau") {
		t.Fatalf("unexpected comparison %+v", c)
	}
	if math.Abs(c.Median-6450) > 1e-6 || math.Abs(c.DeviationPct-(-10)) > 1e-6 || c.Class() != "below" {
		t.Errorf("median/dev/class = %v/%v/%v", c.Median, c.DeviationPct, c.Class())
	}
	if c.Percentile != 0 {
		t.Errorf("percentile = %v, want 0 (cheapest)", c.Percentile)
	}

	// ≥80 m² Neubau has only 3 samples → falls back to the whole district (13).
	c = ix.Compare(mk(1030, 100, 9000, domain.Neubau))
	if c.N != 13 || c.Scope != "1030 Landstraße" {
		t.Errorf("fallback scope = %q n=%d", c.Scope, c.N)
	}

	// Unknown district → Vienna-wide.
	c = ix.Compare(mk(0, 60, 6000, ""))
	if c.Scope != "Vienna" {
		t.Errorf("scope = %q", c.Scope)
	}
}

func TestBuildSkipsImplausibleOldAndDuplicates(t *testing.T) {
	old := mk(1040, 60, 6000, "")
	old.LastSeen = time.Now().Add(-200 * 24 * time.Hour)
	dupA, dupB := mk(1040, 60, 6000, ""), mk(1040, 60, 6000, "")
	dupA.GroupID, dupB.GroupID = 7, 7
	project := mk(1040, 60, 9000, domain.Neubau)
	project.Project = true
	ls := []*domain.Listing{mk(1040, 60, 100, ""), mk(1040, 60, 6000, ""), old, dupA, dupB, project}
	ix := Build(ls, Config{Window: 90 * 24 * time.Hour, MinSample: 1}, time.Now(), nil)
	if _, n := ix.City(); n != 2 {
		t.Errorf("n = %d, want 2 (implausible, stale, duplicate and project unit skipped)", n)
	}
}

func TestReference(t *testing.T) {
	ref, err := ParseReference(strings.NewReader("# comment\npostcode,eur_per_m2\n1030,6200\n1040, 6500.5\n"))
	if err != nil {
		t.Fatal(err)
	}
	if ref[1030] != 6200 || ref[1040] != 6500.5 {
		t.Errorf("ref = %v", ref)
	}
	ix := Build(nil, Config{MinSample: 1}, time.Now(), ref)
	c := ix.Compare(mk(1030, 50, 6820, ""))
	if c.OK || math.Abs(c.RefDeviationPct-10) > 1e-6 {
		t.Errorf("ref comparison = %+v", c)
	}
}
