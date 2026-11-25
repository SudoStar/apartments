package derstandard

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"

	"apartments/internal/domain"
	"apartments/internal/httpx"
	"apartments/internal/source"
)

func mustRead(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestParseSearch(t *testing.T) {
	ls, err := ParseSearch(mustRead(t, "search.html"))
	if err != nil {
		t.Fatal(err)
	}
	// 1 project card with 2 unit rows + 2 regular cards.
	if len(ls) != 4 {
		for _, l := range ls {
			t.Logf("%+v", l)
		}
		t.Fatalf("got %d listings, want 4", len(ls))
	}
	p := ls[0]
	if !p.Project || p.District != 1030 || p.ExternalID != "15323915" || p.Area != 46.72 || p.Rooms != 2 || p.Price != 366000 {
		t.Errorf("project unit = %+v", p)
	}
	l := ls[2]
	if l.Project || l.ExternalID != "15318920" || l.District != 1050 || l.Price != 749000 || l.Rooms != 4 {
		t.Errorf("regular = %+v", l)
	}
	if l.Outdoor != domain.Yes {
		t.Errorf("outdoor = %v, want yes (Freifläche)", l.Outdoor)
	}
	if !strings.HasPrefix(l.URL, "https://immobilien.derstandard.at/detail/") {
		t.Errorf("url = %q", l.URL)
	}
}

func TestParseDetail(t *testing.T) {
	l, err := ParseDetail(mustRead(t, "detail.html"))
	if err != nil {
		t.Fatal(err)
	}
	if l.ExternalID != "15327980" || l.District != 1180 || l.Price != 949000 || l.Area != 148.38 || l.Rooms != 5 {
		t.Errorf("core = %+v", l)
	}
	if l.BuildingType != domain.Altbau || l.Elevator != domain.Yes {
		t.Errorf("building/elevator = %q/%v", l.BuildingType, l.Elevator)
	}
	if l.OperatingCosts != 342.63 {
		t.Errorf("operating costs = %v", l.OperatingCosts)
	}
	if l.Heating != "Etagenheizung" {
		t.Errorf("heating = %q", l.Heating)
	}
	if l.Floor == nil || *l.Floor != 1 {
		t.Errorf("floor = %v, want 1 (from '1. Liftstock' in text)", l.Floor)
	}
}

func TestSearchURL(t *testing.T) {
	if got := SearchURL(1150, 2); got != "https://immobilien.derstandard.at/suche/wien-rudolfsheim-fuenfhaus/kaufen-wohnung?page=2" {
		t.Error(got)
	}
	if got := SearchURL(0, 1); got != "https://immobilien.derstandard.at/suche/wien/kaufen-wohnung" {
		t.Error(got)
	}
}

// fakeFetcher serves fixed bodies by URL and returns HTTP 404 for any other URL.
type fakeFetcher map[string][]byte

func (f fakeFetcher) Get(_ context.Context, url string) ([]byte, error) {
	if b, ok := f[url]; ok {
		return b, nil
	}
	return nil, &httpx.StatusError{URL: url, Code: http.StatusNotFound}
}

func TestSearchStopsAtNotFoundPastLastPage(t *testing.T) {
	f := fakeFetcher{SearchURL(2, 1): mustRead(t, "search.html")}
	s := &Source{f: f}
	var got int
	st, err := s.Search(context.Background(), source.Query{Districts: []int{2}}, func(_ int, ls []domain.Listing) error {
		got += len(ls)
		return nil
	})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if st.Pages != 1 || got == 0 || st.Found != got {
		t.Errorf("Stats = %+v, listings = %d; want 1 page with listings", st, got)
	}
	if !st.Complete {
		t.Error("Complete = false; want true after 404 past the last page")
	}
}

func TestSearchFailsOnNotFoundFirstPage(t *testing.T) {
	s := &Source{f: fakeFetcher{}}
	_, err := s.Search(context.Background(), source.Query{Districts: []int{2}}, func(int, []domain.Listing) error { return nil })
	if !httpx.IsNotFound(err) {
		t.Errorf("err = %v; want HTTP 404", err)
	}
}

func TestApplyPropertyFuel(t *testing.T) {
	var l domain.Listing
	applyProperty(&l, "Heizungsart", "Zentralheizung")
	applyProperty(&l, "Befeuerungsart", "Gas")
	if l.Heating != "Zentralheizung" || l.Fuel != "Gas" {
		t.Errorf("Heating, Fuel = %q, %q; want Zentralheizung, Gas", l.Heating, l.Fuel)
	}
	var none domain.Listing
	applyProperty(&none, "Befeuerungsart", "Keine Angabe")
	if none.Fuel != "" {
		t.Errorf("Fuel = %q for \"Keine Angabe\"; want empty", none.Fuel)
	}
}
