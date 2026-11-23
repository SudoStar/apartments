package willhaben

import (
	"context"
	"os"
	"strings"
	"testing"

	"apartments/internal/domain"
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
	res, err := ParseSearch(mustRead(t, "search.html"))
	if err != nil {
		t.Fatal(err)
	}
	if res.RowsFound < 1000 {
		t.Errorf("RowsFound = %d, want the full Vienna count", res.RowsFound)
	}
	if len(res.Listings) != 7 {
		t.Fatalf("got %d listings, want 7", len(res.Listings))
	}
	l := res.Listings[0]
	if l.ExternalID != "1140962896" || l.District != 1100 || l.Price != 652500 || l.Area != 106 || l.Rooms != 4 {
		t.Errorf("unexpected core fields: %+v", l)
	}
	if l.Floor == nil || *l.Floor != 6 {
		t.Errorf("floor = %v, want 6", l.Floor)
	}
	if !l.HasOutdoorType("Balkon") || !l.HasOutdoorType("Loggia") || l.Outdoor != domain.Yes {
		t.Errorf("outdoor = %v %v", l.OutdoorTypes, l.Outdoor)
	}
	if !strings.HasPrefix(l.URL, "https://www.willhaben.at/iad/immobilien/d/eigentumswohnung/") {
		t.Errorf("URL = %q", l.URL)
	}
	if l.PublishedAt.IsZero() {
		t.Error("PublishedAt not parsed")
	}
	// The listing without price/area must still parse (with zeros).
	last := res.Listings[len(res.Listings)-1]
	if last.Price != 0 || last.Area != 0 {
		t.Errorf("expected unknown price/area for last listing, got %v/%v", last.Price, last.Area)
	}
}

func TestParseDetail(t *testing.T) {
	l, err := ParseDetail(mustRead(t, "detail.html"))
	if err != nil {
		t.Fatal(err)
	}
	if l.ExternalID != "1140962896" || l.District != 1100 {
		t.Errorf("id/district = %q/%d", l.ExternalID, l.District)
	}
	if l.Area != 106.2 {
		t.Errorf("area = %v, want 106.2 (German decimal)", l.Area)
	}
	if l.BuildingType != domain.Neubau || l.YearBuilt == nil || *l.YearBuilt != 2025 {
		t.Errorf("building = %q %v", l.BuildingType, l.YearBuilt)
	}
	if l.Elevator != domain.Yes || l.Parking != domain.Yes {
		t.Errorf("elevator/parking = %v/%v", l.Elevator, l.Parking)
	}
	if l.OutdoorArea != 8.1 {
		t.Errorf("outdoor area = %v, want 8.1", l.OutdoorArea)
	}
	if l.Lat == 0 || l.Lon == 0 || l.Address != "Laxenburger Straße" {
		t.Errorf("location = %v,%v %q", l.Lat, l.Lon, l.Address)
	}
	if !l.Project {
		t.Error("expected project unit")
	}
	if l.CommissionFree != domain.Unknown && l.CommissionFree != domain.Yes {
		t.Errorf("commission = %v", l.CommissionFree)
	}
	if !strings.Contains(l.Description, "Ausstattung:") {
		t.Error("description should include GENERAL_TEXT_ADVERT sections")
	}
	if strings.Contains(l.Description, "<li>") {
		t.Error("description still contains HTML")
	}
}

func TestParseErrors(t *testing.T) {
	if _, err := ParseSearch([]byte("<html>captcha</html>")); err != ErrNoData {
		t.Errorf("err = %v, want ErrNoData", err)
	}
}

func TestSearchURL(t *testing.T) {
	u := SearchURL([]int{1030, 1040}, 2)
	for _, want := range []string{"areaId=117225", "areaId=117226", "page=2", "rows=90"} {
		if !strings.Contains(u, want) {
			t.Errorf("%s missing %s", u, want)
		}
	}
}

type fakeFetcher map[string][]byte

func (f fakeFetcher) Get(_ context.Context, url string) ([]byte, error) {
	if b, ok := f[url]; ok {
		return b, nil
	}
	return f["*"], nil
}

func TestSearchStopsAtMaxPages(t *testing.T) {
	s := &Source{f: fakeFetcher{"*": mustRead(t, "search.html")}}
	var pages int
	st, err := s.Search(context.Background(), source.Query{MaxPages: 2}, func(int, []domain.Listing) error {
		pages++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if pages != 2 || st.Complete {
		t.Errorf("pages = %d complete = %v, want 2 pages, incomplete", pages, st.Complete)
	}
}
