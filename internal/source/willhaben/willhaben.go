// Package willhaben scrapes apartments for sale from willhaben.at.
//
// willhaben is a Next.js site; search and detail pages embed their data as
// JSON in <script id="__NEXT_DATA__">, which is far more stable to parse than
// the rendered HTML.
package willhaben

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"apartments/internal/domain"
	"apartments/internal/extract"
	"apartments/internal/source"
)

const (
	Name        = "willhaben"
	baseURL     = "https://www.willhaben.at"
	searchPath  = "/iad/immobilien/eigentumswohnung/wien"
	rowsPerPage = 90
	// willhaben's areaId for Vienna district N is areaIDBase+N (1010 → 117223).
	areaIDBase      = 117222
	defaultMaxPages = 15
)

func init() {
	source.Register(Name, func(f source.Fetcher) source.Source { return &Source{f: f} })
}

// Source implements source.Source for willhaben.
type Source struct{ f source.Fetcher }

func (*Source) Name() string  { return Name }
func (*Source) Label() string { return "willhaben" }

// SearchURL builds the URL of a search result page.
func SearchURL(districts []int, page int) string {
	v := url.Values{}
	v.Set("rows", strconv.Itoa(rowsPerPage))
	v.Set("page", strconv.Itoa(page))
	for _, d := range districts {
		if dd, ok := domain.DistrictByPostcode(d); ok {
			v.Add("areaId", strconv.Itoa(areaIDBase+dd.Number))
		}
	}
	return baseURL + searchPath + "?" + v.Encode()
}

// Search walks result pages until all results are fetched or MaxPages is hit.
func (s *Source) Search(ctx context.Context, q source.Query, fn source.PageFunc) (source.Stats, error) {
	var st source.Stats
	maxPages := q.MaxPages
	if maxPages <= 0 {
		maxPages = defaultMaxPages
	}
	for page := 1; page <= maxPages; page++ {
		body, err := s.f.Get(ctx, SearchURL(q.Districts, page))
		if err != nil {
			return st, err
		}
		res, err := ParseSearch(body)
		if err != nil {
			return st, fmt.Errorf("page %d: %w", page, err)
		}
		st.Pages++
		st.Found += len(res.Listings)
		if page == 1 {
			q.ReportTotal(min(maxPages, max(1, (res.RowsFound+rowsPerPage-1)/rowsPerPage)))
		}
		if err := fn(page, res.Listings); err != nil {
			return st, err
		}
		if res.RowsReturned == 0 || page*rowsPerPage >= res.RowsFound {
			st.Complete = true
			return st, nil
		}
	}
	return st, nil
}

// Detail fetches the detail page and merges its data into l.
func (s *Source) Detail(ctx context.Context, l *domain.Listing) error {
	body, err := s.f.Get(ctx, l.URL)
	if err != nil {
		return err
	}
	d, err := ParseDetail(body)
	if err != nil {
		return err
	}
	l.Merge(d)
	return nil
}

// --- parsing ---

type nextData struct {
	Props struct {
		PageProps struct {
			SearchResult  *searchResult `json:"searchResult"`
			AdvertDetails *advert       `json:"advertDetails"`
		} `json:"pageProps"`
	} `json:"props"`
}

type searchResult struct {
	RowsFound         int `json:"rowsFound"`
	RowsReturned      int `json:"rowsReturned"`
	AdvertSummaryList struct {
		AdvertSummary []advert `json:"advertSummary"`
	} `json:"advertSummaryList"`
}

type advert struct {
	ID          json.RawMessage `json:"id"`
	Description string          `json:"description"`
	Attributes  struct {
		Attribute []struct {
			Name   string   `json:"name"`
			Values []string `json:"values"`
		} `json:"attribute"`
	} `json:"attributes"`
	AdvertAddressDetails *struct {
		PostCode     string `json:"postCode"`
		AddressLines struct {
			Value []string `json:"value"`
		} `json:"addressLines"`
	} `json:"advertAddressDetails"`
}

func (a *advert) id() string {
	return strings.Trim(string(a.ID), `"`)
}

// attrs flattens the attribute list into name → values.
func (a *advert) attrs() map[string][]string {
	m := make(map[string][]string, len(a.Attributes.Attribute))
	for _, at := range a.Attributes.Attribute {
		m[at.Name] = append(m[at.Name], at.Values...)
	}
	return m
}

var (
	nextDataStart = []byte(`<script id="__NEXT_DATA__" type="application/json">`)
	scriptEnd     = []byte(`</script>`)
)

// ErrNoData means the page did not contain the expected embedded JSON —
// usually a layout change or a bot-protection page.
var ErrNoData = errors.New("willhaben: __NEXT_DATA__ not found (layout change or blocked?)")

func parseNextData(body []byte) (*nextData, error) {
	i := bytes.Index(body, nextDataStart)
	if i < 0 {
		return nil, ErrNoData
	}
	rest := body[i+len(nextDataStart):]
	j := bytes.Index(rest, scriptEnd)
	if j < 0 {
		return nil, ErrNoData
	}
	var nd nextData
	if err := json.Unmarshal(rest[:j], &nd); err != nil {
		return nil, fmt.Errorf("willhaben: decode __NEXT_DATA__: %w", err)
	}
	return &nd, nil
}

// SearchResult is a parsed search page.
type SearchResult struct {
	RowsFound    int
	RowsReturned int
	Listings     []domain.Listing
}

// ParseSearch parses a search result page.
func ParseSearch(body []byte) (*SearchResult, error) {
	nd, err := parseNextData(body)
	if err != nil {
		return nil, err
	}
	sr := nd.Props.PageProps.SearchResult
	if sr == nil {
		return nil, ErrNoData
	}
	out := &SearchResult{RowsFound: sr.RowsFound, RowsReturned: sr.RowsReturned}
	for i := range sr.AdvertSummaryList.AdvertSummary {
		a := &sr.AdvertSummaryList.AdvertSummary[i]
		l := toListing(a)
		if l.ExternalID == "" || l.District == 0 {
			continue // not a Vienna listing or malformed
		}
		out.Listings = append(out.Listings, *l)
	}
	return out, nil
}

// ParseDetail parses a detail page.
func ParseDetail(body []byte) (*domain.Listing, error) {
	nd, err := parseNextData(body)
	if err != nil {
		return nil, err
	}
	a := nd.Props.PageProps.AdvertDetails
	if a == nil {
		return nil, ErrNoData
	}
	l := toListing(a)
	l.DetailFetched = time.Now()
	return l, nil
}

func first(m map[string][]string, keys ...string) string {
	for _, k := range keys {
		if v := m[k]; len(v) > 0 && strings.TrimSpace(v[0]) != "" {
			return strings.TrimSpace(v[0])
		}
	}
	return ""
}

func toListing(a *advert) *domain.Listing {
	m := a.attrs()
	l := &domain.Listing{
		Source:     Name,
		ExternalID: a.id(),
		Title:      first(m, "HEADING"),
	}
	if l.Title == "" {
		l.Title = a.Description
	}
	if l.ExternalID == "" {
		l.ExternalID = first(m, "ADID")
	}
	if seo := first(m, "SEO_URL"); seo != "" {
		l.URL = baseURL + "/iad/" + strings.TrimPrefix(seo, "/")
	} else if l.ExternalID != "" {
		l.URL = baseURL + "/iad/object?adId=" + l.ExternalID
	}
	l.ImageURL = first(m, "MMO")

	pc := first(m, "POSTCODE")
	if pc == "" && a.AdvertAddressDetails != nil {
		pc = a.AdvertAddressDetails.PostCode
	}
	if n, err := strconv.Atoi(pc); err == nil {
		l.District = domain.NormalizePostcode(n)
	}

	l.Price = extract.MustNumber(first(m, "PRICE", "PRICE/AMOUNT", "ESTATE_PRICE/PRICE_SUGGESTION"))
	l.Area = extract.MustNumber(first(m, "ESTATE_SIZE/LIVING_AREA", "ESTATE_SIZE", "ESTATE_SIZE/USEABLE_AREA"))
	l.Rooms = extract.MustNumber(first(m, "NUMBER_OF_ROOMS", "NO_OF_ROOMS"))
	if f := first(m, "FLOOR"); f != "" {
		if n, ok := extract.ParseNumber(f); ok && n >= -2 && n < 40 {
			fl := int(n)
			l.Floor = &fl
		}
	}
	if y := first(m, "CONSTRUCTION_YEAR"); y != "" {
		if n, err := strconv.Atoi(y); err == nil && n > 1500 && n < 2100 {
			l.YearBuilt = &n
		}
	}
	switch bt := first(m, "BUILDING_TYPE"); {
	case strings.Contains(bt, "Altbau"):
		l.BuildingType = domain.Altbau
	case strings.Contains(bt, "Neubau"):
		l.BuildingType = domain.Neubau
	}
	l.Condition = first(m, "BUILDING_CONDITION")
	l.Heating = first(m, "HEATING")
	l.EnergyClass = first(m, "ENERGY_HWB_CLASS")

	if c := first(m, "COORDINATES"); c != "" {
		if lat, lon, ok := strings.Cut(c, ","); ok {
			l.Lat, _ = strconv.ParseFloat(strings.TrimSpace(lat), 64)
			l.Lon, _ = strconv.ParseFloat(strings.TrimSpace(lon), 64)
		}
	}
	addr := first(m, "LOCATION/ADDRESS_1")
	if addr == "" {
		addr = first(m, "LOCATION")
	}
	l.Address = addr

	types := m["FREE_AREA_TYPE_NAME"]
	if len(types) == 0 {
		types = m["FREE_AREA/FREE_AREA_TYPE"]
	}
	for _, t := range types {
		for _, part := range strings.Split(t, ",") {
			if part = strings.TrimSpace(part); part != "" && !isNumeric(part) {
				l.AddOutdoorType(part)
			}
		}
	}
	for _, v := range m["FREE_AREA/FREE_AREA_AREA"] {
		l.OutdoorArea += extract.MustNumber(v)
	}

	for _, p := range m["ESTATE_PREFERENCE"] {
		switch strings.ToLower(p) {
		case "fahrstuhl", "lift", "aufzug":
			l.Elevator = domain.Yes
		case "garage", "parkplatz", "tiefgarage", "stellplatz":
			l.Parking = domain.Yes
		}
	}
	if first(m, "PROJECT_ID", "PROJECT/UNIT_PRICE_FROM") != "" {
		l.Project = true
	}
	if ms := first(m, "PUBLISHED"); ms != "" {
		if n, err := strconv.ParseInt(ms, 10, 64); err == nil {
			l.PublishedAt = time.UnixMilli(n).UTC()
		}
	}

	// Description: main text plus the structured "GENERAL_TEXT_ADVERT/*"
	// sections (Ausstattung, Lage, Preis-Detailinformation, …), which often
	// contain Betriebskosten, floor, elevator and commission information.
	var desc []string
	if d := first(m, "DESCRIPTION"); d != "" {
		desc = append(desc, extract.StripHTML(d))
	}
	for _, at := range a.Attributes.Attribute {
		if section, ok := strings.CutPrefix(at.Name, "GENERAL_TEXT_ADVERT/"); ok && len(at.Values) > 0 {
			desc = append(desc, section+":\n"+extract.StripHTML(at.Values[0]))
		}
	}
	l.Description = strings.Join(desc, "\n\n")
	extract.Enrich(l)
	return l
}

func isNumeric(s string) bool {
	_, err := strconv.Atoi(s)
	return err == nil
}
