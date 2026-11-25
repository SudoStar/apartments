package immobilienscout24

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"

	"apartments/internal/domain"
	"apartments/internal/extract"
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

// statePage wraps a results JSON object into a minimal search page.
func statePage(results string) []byte {
	return []byte(`<html><body><script>window.__INITIAL_STATE__={"searchUI":{"aggregations":undefined},` +
		`"reduxAsyncConnect":{"pageData":{"results":` + results + `}}}` + "\nwindow.E2E_MODE=false\n</script></body></html>")
}

func TestSearchURL(t *testing.T) {
	tests := map[[2]int]string{
		{0, 1}:    baseURL + "/regional/wien/wien/wohnung-kaufen",
		{1020, 1}: baseURL + "/regional/wien/wien/2-bezirk-leopoldstadt/wohnung-kaufen",
		{1150, 3}: baseURL + "/regional/wien/wien/15-bezirk-rudolfsheim-fuenfhaus/wohnung-kaufen/seite-3",
	}
	for in, want := range tests {
		if got := SearchURL(in[0], in[1]); got != want {
			t.Errorf("SearchURL(%d, %d) = %q, want %q", in[0], in[1], got, want)
		}
	}
}

func TestParseSearch(t *testing.T) {
	res, err := ParseSearch(mustRead(t, "search.html"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Hits != 4 || res.TotalPages != 40 {
		t.Errorf("Hits, TotalPages = %d, %d; want 4, 40", res.Hits, res.TotalPages)
	}
	// The project container is skipped.
	if len(res.Listings) != 3 {
		t.Fatalf("got %d listings, want 3", len(res.Listings))
	}
	l := res.Listings[0]
	if l.ExternalID != "6aedac5ec9369bb8e16b5b0b" || l.URL != baseURL+"/expose/6aedac5ec9369bb8e16b5b0b" {
		t.Errorf("id/url: %q %q", l.ExternalID, l.URL)
	}
	if l.Price != 948000 || l.Area != 126.79 || l.Rooms != 4 || l.District != 1020 {
		t.Errorf("price/area/rooms/district: %v %v %v %v", l.Price, l.Area, l.Rooms, l.District)
	}
	if l.BuildingType != domain.Altbau || !l.HasOutdoorType("Balkon") || !l.HasOutdoorType("Terrasse") {
		t.Errorf("badges: building %q, outdoor %v", l.BuildingType, l.OutdoorTypes)
	}
	if !l.HasLocation() || l.GeoPrecision != "portal" || l.PublishedAt.IsZero() {
		t.Errorf("location/date: %v,%v %q %v", l.Lat, l.Lon, l.GeoPrecision, l.PublishedAt)
	}
	if !strings.HasPrefix(l.Title, "*** ALLIÉ 13") {
		t.Errorf("title %q", l.Title)
	}
	if p := res.Listings[1]; p.Parking != domain.Yes {
		t.Errorf("parking badge: %v", p.Parking)
	}
	if a := res.Listings[2]; a.Address != "Novaragasse 41" || a.District != 1020 {
		t.Errorf("address %q, district %d", a.Address, a.District)
	}
}

func TestParseSearchBadgesAndPrivate(t *testing.T) {
	page := statePage(`{"pagination":{"totalPages":1},"hits":[{"exposeId":"abc123","links":{"targetURL":"/expose/abc123"},` +
		`"addressString":"1100 Wien","headline":"Neubau &amp; Balkon","primaryPrice":300000,"primaryArea":60,"numberOfRooms":2,` +
		`"isPrivate":true,"location":null,"meta":{"hasChildren":false},"geoHierarchy":["009","009001","009001010"],` +
		`"typedBadges":[{"details":{"value":"DEVELOPER_LISTING_RESIDENTIAL"}},{"details":{"lines":["U1"],"stop":"Reumannplatz"}}]}]}`)
	res, err := ParseSearch(page)
	if err != nil || len(res.Listings) != 1 {
		t.Fatalf("ParseSearch: %v, %d listings", err, len(res.Listings))
	}
	l := res.Listings[0]
	if l.URL != baseURL+"/expose/abc123" || l.Title != "Neubau & Balkon" || l.Address != "" || l.District != 1100 {
		t.Errorf("url %q, title %q, address %q, district %d", l.URL, l.Title, l.Address, l.District)
	}
	if !l.Project || l.BuildingType != domain.Neubau || l.CommissionFree != domain.Yes || l.HasLocation() {
		t.Errorf("project %v, building %q, commission-free %v, location %v", l.Project, l.BuildingType, l.CommissionFree, l.HasLocation())
	}
}

func TestParseSearchNoState(t *testing.T) {
	if _, err := ParseSearch([]byte("<html><body>Access denied</body></html>")); err != ErrNoState {
		t.Errorf("err = %v, want ErrNoState", err)
	}
}

func TestDistrictFromGeo(t *testing.T) {
	if got := districtFromGeo([]string{"009", "009001", "009001023"}); got != 1230 {
		t.Errorf("got %d, want 1230", got)
	}
	if got := districtFromGeo([]string{"009", "009001"}); got != 0 {
		t.Errorf("got %d, want 0", got)
	}
}

func TestParseDetail(t *testing.T) {
	l, err := ParseDetail(mustRead(t, "detail.html"))
	if err != nil {
		t.Fatal(err)
	}
	if l.ExternalID != "6a422b2946532fb085cc6d58" || l.Price != 400000 || l.Area != 89.83 || l.District != 1020 {
		t.Errorf("id/price/area/district: %q %v %v %v", l.ExternalID, l.Price, l.Area, l.District)
	}
	if l.Heating != "Etagenheizung, Ofenheizung, Zentralheizung" || l.Fuel != "Gas, Alternativ" {
		t.Errorf("heating %q, fuel %q", l.Heating, l.Fuel)
	}
	if extract.GasHeating(l) != domain.Yes {
		t.Error("should count as gas heating")
	}
	if l.EnergyClass != "C" || l.Elevator != domain.Yes || l.CommissionFree != domain.No || l.Condition != "Gepflegt" {
		t.Errorf("energy %q, elevator %v, commission-free %v, condition %q", l.EnergyClass, l.Elevator, l.CommissionFree, l.Condition)
	}
	if l.OperatingCosts != 179.66+17.97 {
		t.Errorf("operating costs %v, want gross 197.63", l.OperatingCosts)
	}
	if l.Floor != nil {
		t.Errorf("floor %d, want unknown (\"-\")", *l.Floor)
	}
	// Full text from the page, not the truncated JSON-LD description.
	if !strings.Contains(l.Description, "Gaszentralheizung") || strings.Contains(l.Description, "…") {
		t.Errorf("description not complete: %.200q", l.Description)
	}
	if !strings.Contains(l.Description, "Alliiertenstraße\n") {
		t.Errorf("heading not separated from the text: %.120q", l.Description)
	}
}

func TestParseDetailAltbau(t *testing.T) {
	l, err := ParseDetail(mustRead(t, "detail_altbau.html"))
	if err != nil {
		t.Fatal(err)
	}
	if l.Floor == nil || *l.Floor != 3 || l.YearBuilt == nil || *l.YearBuilt != 1900 {
		t.Errorf("floor %v, year %v", l.Floor, l.YearBuilt)
	}
	if l.BuildingType != domain.Altbau || l.Condition != "Erstbezug" {
		t.Errorf("building %q, condition %q", l.BuildingType, l.Condition)
	}
	if l.Heating != "Fußbodenheizung" || l.Fuel != "Luftwärmepumpe" || extract.GasHeating(l) != domain.No {
		t.Errorf("heating %q, fuel %q", l.Heating, l.Fuel)
	}
	if !l.HasOutdoorType("Terrasse") || !l.HasOutdoorType("Balkon") || l.OutdoorArea != 10.61+3.42 {
		t.Errorf("outdoor %v, area %v", l.OutdoorTypes, l.OutdoorArea)
	}
}

func TestParseDetailNoJSONLD(t *testing.T) {
	if _, err := ParseDetail([]byte("<html><body></body></html>")); err == nil {
		t.Error("want error for a page without JSON-LD")
	}
}

// fakeFetcher serves fixed bodies by URL and returns HTTP 404 for others.
type fakeFetcher map[string][]byte

func (f fakeFetcher) Get(_ context.Context, url string) ([]byte, error) {
	if b, ok := f[url]; ok {
		return b, nil
	}
	return nil, &httpx.StatusError{URL: url, Code: http.StatusNotFound}
}

func hitJSON(id string) string {
	return `{"exposeId":"` + id + `","links":{},"addressString":"1020 Wien","headline":"x","primaryPrice":1,"meta":{}}`
}

func TestSearchPaging(t *testing.T) {
	empty := statePage(`{"pagination":{"totalPages":40},"hits":[]}`)
	tests := []struct {
		name  string
		pages map[string][]byte
		want  int // pages fetched successfully
	}{
		{"empty page past the end", map[string][]byte{
			SearchURL(1020, 1): statePage(`{"pagination":{"totalPages":40},"hits":[` + hitJSON("a") + `]}`),
			SearchURL(1020, 2): empty,
		}, 2},
		{"404 past the end", map[string][]byte{
			SearchURL(1020, 1): statePage(`{"pagination":{"totalPages":40},"hits":[` + hitJSON("a") + `]}`),
		}, 1},
		{"last page reached", map[string][]byte{
			SearchURL(1020, 1): statePage(`{"pagination":{"totalPages":1},"hits":[` + hitJSON("a") + `]}`),
		}, 1},
		{"page of only project containers continues", map[string][]byte{
			SearchURL(1020, 1): statePage(`{"pagination":{"totalPages":2},"hits":[{"exposeId":"p","meta":{"hasChildren":true}}]}`),
			SearchURL(1020, 2): statePage(`{"pagination":{"totalPages":2},"hits":[` + hitJSON("a") + `]}`),
		}, 2},
		{"repeated page stops", map[string][]byte{
			SearchURL(1020, 1): statePage(`{"pagination":{"totalPages":40},"hits":[` + hitJSON("a") + `]}`),
			SearchURL(1020, 2): statePage(`{"pagination":{"totalPages":40},"hits":[` + hitJSON("a") + `]}`),
		}, 2},
	}
	for _, tt := range tests {
		s := &Source{f: fakeFetcher(tt.pages)}
		got := 0
		st, err := s.Search(context.Background(), source.Query{Districts: []int{1020}}, func(_ int, ls []domain.Listing) error {
			got += len(ls)
			return nil
		})
		if err != nil {
			t.Errorf("%s: %v", tt.name, err)
			continue
		}
		if st.Pages != tt.want || got != 1 || !st.Complete {
			t.Errorf("%s: pages %d (want %d), listings %d (want 1), complete %v", tt.name, st.Pages, tt.want, got, st.Complete)
		}
	}
}

func TestSearchFailsOnNotFoundFirstPage(t *testing.T) {
	s := &Source{f: fakeFetcher{}}
	_, err := s.Search(context.Background(), source.Query{Districts: []int{1020}}, func(int, []domain.Listing) error { return nil })
	if !httpx.IsNotFound(err) {
		t.Errorf("err = %v; want HTTP 404", err)
	}
}

func TestSearchAllDistricts(t *testing.T) {
	var urls []string
	s := &Source{f: recordingFetcher{&urls}}
	if _, err := s.Search(context.Background(), source.Query{}, func(int, []domain.Listing) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if len(urls) != 23 || !strings.Contains(urls[22], "/23-bezirk-liesing/") {
		t.Errorf("fetched %d URLs, last %q; want one per district", len(urls), urls[len(urls)-1])
	}
}

// recordingFetcher records URLs and serves empty result pages.
type recordingFetcher struct{ urls *[]string }

func (r recordingFetcher) Get(_ context.Context, url string) ([]byte, error) {
	*r.urls = append(*r.urls, url)
	return statePage(`{"pagination":{"totalPages":0},"hits":[]}`), nil
}
