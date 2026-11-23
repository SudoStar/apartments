package extract

import (
	"testing"

	"apartments/internal/domain"
)

func TestParseNumber(t *testing.T) {
	cases := map[string]float64{
		"€ 652.500":            652500,
		"652500.0":             652500,
		"6155.66":              6155.66,
		"106,2":                106.2,
		"€ 1.234.567,89":       1234567.89,
		"342,63 €":             342.63,
		"ab € 366.000":         366000,
		"1'200":                1200,
		"Betriebskosten 250.-": 250,
	}
	for in, want := range cases {
		got, ok := ParseNumber(in)
		if !ok || got != want {
			t.Errorf("ParseNumber(%q) = %v, %v; want %v", in, got, ok, want)
		}
	}
	if _, ok := ParseNumber("Preis auf Anfrage"); ok {
		t.Error("expected no number")
	}
}

func TestEnrich(t *testing.T) {
	tests := []struct {
		name  string
		text  string
		check func(*domain.Listing) bool
	}{
		{"elevator", "Wohnung im 3. Stock mit Lift", func(l *domain.Listing) bool { return l.Elevator == domain.Yes && *l.Floor == 3 }},
		{"no elevator", "Altbau, 4. Stock ohne Lift", func(l *domain.Listing) bool { return l.Elevator == domain.No && l.BuildingType == domain.Altbau }},
		{"floor count not floor", "Anzahl Etagen: 12", func(l *domain.Listing) bool { return l.Floor == nil }},
		{"ground floor", "Gartenwohnung im Erdgeschoss", func(l *domain.Listing) bool { return l.Floor != nil && *l.Floor == 0 && l.HasOutdoorType("Garten") }},
		{"commission free", "Provisionsfrei für den Käufer!", func(l *domain.Listing) bool { return l.CommissionFree == domain.Yes }},
		{"commission", "Provision: 3 % zzgl. USt.", func(l *domain.Listing) bool { return l.CommissionFree == domain.No }},
		{"rented", "Die Wohnung ist unbefristet vermietet.", func(l *domain.Listing) bool { return l.Rented == domain.Yes }},
		{"not rented", "unvermietet, sofort beziehbar", func(l *domain.Listing) bool { return l.Rented == domain.No }},
		{"leasehold", "Baurechtswohnung bis 2090", func(l *domain.Listing) bool { return l.Leasehold == domain.Yes }},
		{"op costs", "Betriebskosten: € 245,50 monatlich", func(l *domain.Listing) bool { return l.OperatingCosts == 245.5 }},
		{"op costs skip year", "Die monatlichen Betriebskosten für 2026 betragen insgesamt EUR 287,40", func(l *domain.Listing) bool { return l.OperatingCosts == 287.4 }},
		{"op costs implausible", "Betriebskosten werden 1x jährlich abgerechnet", func(l *domain.Listing) bool { return l.OperatingCosts == 0 }},
		{"year", "Baujahr 1902, generalsaniert", func(l *domain.Listing) bool { return *l.YearBuilt == 1902 && l.BuildingType == domain.Altbau }},
		{"district Neubau is not building type", "Wohnung in 1070 Wien-Neubau", func(l *domain.Listing) bool { return l.BuildingType == "" }},
		{"balcony", "sonniger Balkon und Tiefgarage", func(l *domain.Listing) bool { return l.HasOutdoorType("Balkon") && l.Parking == domain.Yes }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := &domain.Listing{Description: tt.text}
			Enrich(l)
			if !tt.check(l) {
				t.Errorf("unexpected result for %q: %+v", tt.text, l)
			}
		})
	}
}

func TestEnrichKeepsStructuredData(t *testing.T) {
	l := &domain.Listing{Description: "kein Lift", Elevator: domain.Yes}
	Enrich(l)
	if l.Elevator != domain.Yes {
		t.Error("structured value overwritten by text heuristic")
	}
}

func TestEnrichRepairsImplausibleOperatingCosts(t *testing.T) {
	l := &domain.Listing{Area: 90, OperatingCosts: 2026,
		Description: "Die monatlichen Betriebskosten für 2026 betragen insgesamt EUR 287,40"}
	Enrich(l)
	if l.OperatingCosts != 287.4 {
		t.Errorf("operating costs = %v, want 287.4", l.OperatingCosts)
	}
}

func TestStripHTML(t *testing.T) {
	got := StripHTML("<ul><li>Balkon</li><li>Lift &amp; Keller</li></ul><p>Text<br>neu</p>")
	want := "• Balkon\n• Lift & Keller\nText\nneu"
	if got != want {
		t.Errorf("got %q want %q", got, want)
	}
}
