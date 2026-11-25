package geocode

import (
	"context"
	"net/url"
	"os"
	"strings"
	"testing"
)

type fixtureFetcher struct{}

func (fixtureFetcher) Get(_ context.Context, raw string) ([]byte, error) {
	u, _ := url.Parse(raw)
	name := strings.NewReplacer(" ", "_", "ß", "ss").Replace(u.Query().Get("Address"))
	return os.ReadFile("testdata/" + name + ".json")
}

func TestQuery(t *testing.T) {
	for in, want := range map[string]string{
		"Diehlgasse 42/23":                      "Diehlgasse 42",
		"Kliebergasse":                          "Kliebergasse",
		"Hilde-Güden-Promenade 9/41":            "Hilde-Güden-Promenade 9",
		"Karlsplatz, Theresianum":               "Karlsplatz",
		"Wien, 05. Bezirk, Margareten":          "",
		"Wien Hbf, U-Bahn U1, Elisabethviertel": "",
		"":                                      "",
	} {
		got, ok := Query(in)
		if got != want || ok != (want != "") {
			t.Errorf("Query(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
}

func TestLookup(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		q        string
		district int
		found    bool
		prec     string
	}{
		{"Diehlgasse 42", 1050, true, Address},
		{"Diehlgasse 42", 1030, false, ""}, // wrong district
		{"Kliebergasse", 1050, true, Street},
		{"Kliebergasse 999", 1050, true, Street}, // unknown number → street
		{"Favoritenstraße", 1040, false, ""},     // too long to be useful
		{"Gibtsnichtgasse", 1050, false, ""},     // fuzzy matches rejected
	}
	for _, c := range cases {
		r, found, err := Lookup(ctx, fixtureFetcher{}, c.q, c.district)
		if err != nil {
			t.Fatalf("%s: %v", c.q, err)
		}
		if found != c.found || r.Precision != c.prec {
			t.Errorf("Lookup(%q, %d) = %+v, %v", c.q, c.district, r, found)
		}
		if found && (r.Lat < 48.1 || r.Lat > 48.35) {
			t.Errorf("%s: bad coordinates %+v", c.q, r)
		}
	}
}
