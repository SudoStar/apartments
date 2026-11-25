package transit

import (
	"fmt"
	"strings"
	"testing"
)

func TestStopsLoaded(t *testing.T) {
	counts := map[Kind]int{}
	for _, s := range Stops() {
		counts[s.Kind]++
		if s.Lat < 48.1 || s.Lat > 48.35 || s.Lon < 16.15 || s.Lon > 16.6 {
			t.Errorf("stop outside Vienna: %+v", s)
		}
	}
	if counts[Subway] < 100 || counts[Rail] < 30 || counts[Tram] < 400 {
		t.Errorf("unexpected stop counts %v", counts)
	}
	for _, l := range []string{"U1", "U2", "U3", "U4", "U6", "S45", "49", "D"} {
		if _, ok := LineKind(l); !ok {
			t.Errorf("line %s missing", l)
		}
	}
}

func TestNearest(t *testing.T) {
	// Diehlgasse 42, 1050 — Pilgramgasse (U4) and Margaretengürtel (U4) are close.
	ns := Nearest(48.186002, 16.347959, 1000)
	if len(ns) == 0 {
		t.Fatal("no stops near Diehlgasse")
	}
	var u4 *Near
	for i := range ns {
		if ns[i].Line == "U4" {
			u4 = &ns[i]
			break
		}
	}
	if u4 == nil || u4.Distance > 800 {
		t.Errorf("U4 not found near Diehlgasse: %v", ns)
	}
	for i := 1; i < len(ns); i++ {
		if ns[i].Distance < ns[i-1].Distance {
			t.Fatal("not sorted")
		}
	}
	if s := Summary(ns, 3); s == "" || strings.Count(s, " · ") > 2 {
		t.Errorf("summary %q", s)
	}
}

func TestMentions(t *testing.T) {
	type want struct {
		line string
		kind Kind
		dist float64
	}
	cases := []struct {
		text string
		want []want // subset that must be present
		not  []string
	}{
		{"U-Bahn <500m\nStraßenbahn <1.000m\nAngaben Entfernung Luftlinie", []want{{"", Subway, 500}, {"", Tram, 1000}}, nil},
		{"U-Bahnstation Taborstraße (U2) in nur 5 Minuten erreichbar.", []want{{"U2", Subway, 400}}, nil},
		{"U-Bahn: U3 Schlachthausgasse (15 Min.), U1 Hauptbahnhof (15 Min.)", []want{{"U3", Subway, 1200}, {"U1", Subway, 1200}}, nil},
		{"Straßenbahn: Linie 18 (Wildgansplatz, 2 Min.), Linie 71 (St. Marx, 3 Min.)", []want{{"18", Tram, 160}, {"71", Tram, 240}}, nil},
		{"Straßenbahnlinien 2 und 5 direkt vor der Haustür.", []want{{"2", Tram, 80}, {"5", Tram, 80}}, nil},
		{"Nähe U6 Gumpendorfer Straße", []want{{"U6", Subway, AssumedDistance}}, nil},
		{"Buslinien 77A und 80B mit Anbindung an U2 Stadion", nil, []string{"U2"}},
		{"Hauptbahnhof Wien: 7 Minuten mit der Straßenbahn", []want{{"", Tram, AssumedDistance}}, nil},
		{"S-Bahn: Station St. Marx (2 Min.) und S80", []want{{"", Rail, 160}, {"S80", Rail, AssumedDistance}}, nil},
		{"Wohnung U5 Top 3, Stiege S9", nil, []string{"U5", "S9"}},
	}
	for _, c := range cases {
		got := Mentions(c.text)
		str := fmt.Sprint(got)
		for _, w := range c.want {
			found := false
			for _, m := range got {
				if m.Line == w.line && m.Kind == w.kind && m.Distance == w.dist {
					found = true
				}
			}
			if !found {
				t.Errorf("%q: missing %v in %s", c.text, w, str)
			}
		}
		for _, n := range c.not {
			for _, m := range got {
				if m.Line == n {
					t.Errorf("%q: unexpected %s in %s", c.text, n, str)
				}
			}
		}
	}
}

func TestBrief(t *testing.T) {
	got := Brief(0, 0, "U-Bahn und Straßenbahn in der Nähe: U6, U3, Straßenbahnlinien 5 und 12. S-Bahn erreichbar.")
	if want := "U6, U3 · S-Bahn · tram 5, 12 (per description)"; got != want {
		t.Errorf("Brief = %q, want %q", got, want)
	}
	if got := Brief(48.1908, 16.3378, ""); !strings.HasPrefix(got, "U6 Gumpendorfer Straße") {
		t.Errorf("Brief at U6 = %q", got)
	}
	if got := Brief(0, 0, "Ruhige Lage"); got != "" {
		t.Errorf("Brief without info = %q", got)
	}
}
