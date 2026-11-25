// Package immobilienscout24 scrapes apartments for sale from immobilienscout24.at.
//
// Search pages embed their results as JSON in window.__INITIAL_STATE__ (a JS
// object literal: JSON plus bare `undefined`). Detail pages ("Exposés") carry
// a schema.org JSON-LD graph plus server-rendered sections (key facts, costs,
// Merkmale, Ausstattung, Heizung, Beschreibung) whose CSS class names have
// build hashes, so sections are found by their headings and class prefixes.
package immobilienscout24

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"

	"apartments/internal/domain"
	"apartments/internal/extract"
	"apartments/internal/httpx"
	"apartments/internal/source"
)

const (
	Name            = "immobilienscout24"
	baseURL         = "https://www.immobilienscout24.at"
	defaultMaxPages = 40
)

func init() {
	source.Register(Name, func(f source.Fetcher) source.Source { return &Source{f: f} })
}

// Source implements source.Source for ImmoScout24 Austria.
type Source struct{ f source.Fetcher }

func (*Source) Name() string  { return Name }
func (*Source) Label() string { return "ImmoScout24" }

// SearchURL builds a search page URL for one district (0 = all of Vienna).
func SearchURL(district, page int) string {
	u := baseURL + "/regional/wien/wien"
	if d, ok := domain.DistrictByPostcode(district); ok {
		u += "/" + strconv.Itoa(d.Number) + "-bezirk-" + d.Slug
	}
	u += "/wohnung-kaufen"
	if page > 1 {
		u += "/seite-" + strconv.Itoa(page)
	}
	return u
}

// Search queries each district separately: a search lists at most 100 pages
// of 15, far fewer than Vienna's listings. With no districts given, it walks
// all 23. It pages until a page yields no new listings, the last page is
// reached, or the site answers 404 past the end.
func (s *Source) Search(ctx context.Context, q source.Query, fn source.PageFunc) (source.Stats, error) {
	var st source.Stats
	maxPages := q.MaxPages
	if maxPages <= 0 {
		maxPages = defaultMaxPages
	}
	districts := q.Districts
	if len(districts) == 0 {
		for _, d := range domain.Districts {
			districts = append(districts, d.Postcode)
		}
	}
	complete := true
	pageNo := 0
	for i, d := range districts {
		seen := map[string]bool{}
		districtDone := false
		for page := 1; page <= maxPages; page++ {
			body, err := s.f.Get(ctx, SearchURL(d, page))
			if err != nil {
				if page > 1 && httpx.IsNotFound(err) {
					districtDone = true
					break
				}
				return st, err
			}
			res, err := ParseSearch(body)
			if err != nil {
				return st, fmt.Errorf("district %d page %d: %w", d, page, err)
			}
			st.Pages++
			if page == 1 && i == 0 {
				q.ReportTotal(min(res.TotalPages, maxPages) * len(districts))
			}
			var fresh []domain.Listing
			for _, l := range res.Listings {
				if l.District == 0 {
					l.District = domain.NormalizePostcode(d)
				}
				if !seen[l.ExternalID] {
					seen[l.ExternalID] = true
					fresh = append(fresh, l)
				}
			}
			// Stop past the end (no hits) or when the site repeats itself. A
			// page of only project containers has hits but no listings.
			if res.Hits == 0 || (len(fresh) == 0 && len(res.Listings) > 0) {
				districtDone = true
				break
			}
			st.Found += len(fresh)
			if len(fresh) > 0 {
				pageNo++
				if err := fn(pageNo, fresh); err != nil {
					return st, err
				}
			}
			if res.TotalPages > 0 && page >= res.TotalPages {
				districtDone = true
				break
			}
		}
		complete = complete && districtDone
		if rest := len(districts) - i - 1; rest > 0 {
			q.ReportTotal(st.Pages + (st.Pages*rest+i)/(i+1))
		}
	}
	st.Complete = complete
	return st, nil
}

// Detail fetches the Exposé page and merges its data into l.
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

// ErrNoState means the page had no parsable __INITIAL_STATE__.
var ErrNoState = errors.New("immobilienscout24: no search state found (layout change or blocked?)")

// SearchResult is one parsed search page.
type SearchResult struct {
	Listings   []domain.Listing
	Hits       int // hits on the page, including skipped project containers
	TotalPages int
}

type hit struct {
	ExposeID string `json:"exposeId"`
	Links    struct {
		TargetURL   string `json:"targetURL"`
		AbsoluteURL string `json:"absoluteURL"`
	} `json:"links"`
	AddressString string   `json:"addressString"`
	Headline      string   `json:"headline"`
	PrimaryPrice  *float64 `json:"primaryPrice"`
	PrimaryArea   *float64 `json:"primaryArea"`
	NumberOfRooms *float64 `json:"numberOfRooms"`
	IsPrivate     bool     `json:"isPrivate"`
	Location      *struct {
		Lat float64 `json:"lat"`
		Lon float64 `json:"lon"`
	} `json:"location"`
	Meta struct {
		HasChildren bool `json:"hasChildren"`
	} `json:"meta"`
	DateCreated  string   `json:"dateCreated"`
	GeoHierarchy []string `json:"geoHierarchy"`
	TypedBadges  []struct {
		Details struct {
			Value string `json:"value"`
		} `json:"details"`
	} `json:"typedBadges"`
	PrimaryPictureImageProps struct {
		Src string `json:"src"`
	} `json:"primaryPictureImageProps"`
}

type searchState struct {
	ReduxAsyncConnect struct {
		PageData struct {
			Results *struct {
				Hits       []hit `json:"hits"`
				Pagination struct {
					TotalPages int `json:"totalPages"`
				} `json:"pagination"`
			} `json:"results"`
		} `json:"pageData"`
	} `json:"reduxAsyncConnect"`
}

var (
	reState     = regexp.MustCompile(`(?s)window\.__INITIAL_STATE__=(.*?)\n\s*(?:window\.|</script>)`)
	reUndefined = regexp.MustCompile(`([:,\[])undefined([,\]}])`)
	reZip       = regexp.MustCompile(`\b(1\d{3})\b`)
	reExposeID  = regexp.MustCompile(`/expose/([0-9a-zA-Z]+)`)
)

// initialState extracts the __INITIAL_STATE__ object as JSON.
func initialState(body []byte) ([]byte, bool) {
	m := reState.FindSubmatch(body)
	if m == nil {
		return nil, false
	}
	js := bytes.TrimRight(bytes.TrimSpace(m[1]), ";")
	// Applied twice so that adjacent values (",undefined,undefined]") are all
	// replaced; the matches share their delimiters.
	for range 2 {
		js = reUndefined.ReplaceAll(js, []byte("${1}null${2}"))
	}
	return js, true
}

// ParseSearch parses a search result page. Project containers (new-build
// developments with units) are skipped: their units appear as listings of
// their own, with prices, further down the results.
func ParseSearch(body []byte) (SearchResult, error) {
	js, ok := initialState(body)
	if !ok {
		return SearchResult{}, ErrNoState
	}
	var st searchState
	if err := json.Unmarshal(js, &st); err != nil {
		return SearchResult{}, fmt.Errorf("immobilienscout24: decode state: %w", err)
	}
	r := st.ReduxAsyncConnect.PageData.Results
	if r == nil {
		return SearchResult{}, ErrNoState
	}
	res := SearchResult{Hits: len(r.Hits), TotalPages: r.Pagination.TotalPages}
	for _, h := range r.Hits {
		if h.Meta.HasChildren || h.ExposeID == "" {
			continue
		}
		res.Listings = append(res.Listings, h.listing())
	}
	return res, nil
}

func (h *hit) listing() domain.Listing {
	l := domain.Listing{
		Source:     Name,
		ExternalID: h.ExposeID,
		URL:        h.Links.AbsoluteURL,
		Title:      strings.TrimSpace(html.UnescapeString(h.Headline)),
		ImageURL:   h.PrimaryPictureImageProps.Src,
	}
	if l.URL == "" {
		l.URL = baseURL + "/expose/" + h.ExposeID
	}
	for _, p := range []struct {
		dst *float64
		src *float64
	}{{&l.Price, h.PrimaryPrice}, {&l.Area, h.PrimaryArea}, {&l.Rooms, h.NumberOfRooms}} {
		if p.src != nil && *p.src > 0 {
			*p.dst = *p.src
		}
	}
	l.Address, l.District = splitAddress(h.AddressString)
	if l.District == 0 {
		l.District = districtFromGeo(h.GeoHierarchy)
	}
	if h.Location != nil && h.Location.Lat != 0 && h.Location.Lon != 0 {
		l.Lat, l.Lon = h.Location.Lat, h.Location.Lon
		l.GeoPrecision = "portal"
	}
	if t, err := time.Parse(time.RFC3339, h.DateCreated); err == nil {
		l.PublishedAt = t
	}
	if h.IsPrivate {
		// Private sellers charge no commission.
		l.CommissionFree = domain.Yes
	}
	for _, b := range h.TypedBadges {
		switch b.Details.Value {
		case "OLDBUILDING":
			l.BuildingType = domain.Altbau
		case "BALCONY":
			l.AddOutdoorType("Balkon")
		case "TERRACE":
			l.AddOutdoorType("Terrasse")
		case "LOGGIA":
			l.AddOutdoorType("Loggia")
		case "GARDEN":
			l.AddOutdoorType("Garten")
		case "PARKING_GENERIC", "GARAGE", "PARKING_SPACE":
			l.Parking = domain.Yes
		case "FREE_OF_COMMISSION":
			l.CommissionFree = domain.Yes
		case "DEVELOPER_LISTING_RESIDENTIAL":
			l.Project = true
		}
	}
	if l.Project && l.BuildingType == "" {
		l.BuildingType = domain.Neubau
	}
	extract.Enrich(&l)
	return l
}

// splitAddress splits "Novaragasse 41, 1020 Wien" into the street part and
// the district postcode. Addresses without a street ("1020 Wien,Leopoldstadt")
// give an empty street.
func splitAddress(s string) (street string, district int) {
	s = strings.Join(strings.Fields(s), " ")
	parts := strings.Split(s, ",")
	var streetParts []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if m := reZip.FindStringSubmatch(p); m != nil && district == 0 {
			n, _ := strconv.Atoi(m[1])
			district = domain.NormalizePostcode(n)
			continue
		}
		if district == 0 && p != "" {
			streetParts = append(streetParts, p)
		}
	}
	return strings.TrimSpace(strings.Trim(strings.Join(streetParts, ", "), ".")), district
}

// districtFromGeo reads the district from the geo hierarchy codes
// ("009" Vienna state, "009001" Vienna, "009001002" 2nd district).
func districtFromGeo(codes []string) int {
	for _, c := range codes {
		if len(c) == 9 && strings.HasPrefix(c, "009001") {
			if n, err := strconv.Atoi(c[6:]); err == nil && n >= 1 && n <= 23 {
				return 1000 + n*10
			}
		}
	}
	return 0
}

// graph is the subset of the Exposé JSON-LD graph used here.
type graph struct {
	Graph []struct {
		Type        string `json:"@type"`
		URL         string `json:"url"`
		Name        string `json:"name"`
		Description string `json:"description"`
		DatePosted  string `json:"datePosted"`
		FloorSize   *struct {
			Value float64 `json:"value"`
		} `json:"floorSize"`
		NumberOfRooms float64 `json:"numberOfRooms"`
		Address       *struct {
			StreetAddress string `json:"streetAddress"`
			PostalCode    string `json:"postalCode"`
		} `json:"address"`
		Offers *struct {
			Price float64 `json:"price"`
		} `json:"offers"`
	} `json:"@graph"`
}

// ParseDetail parses an Exposé page.
func ParseDetail(body []byte) (*domain.Listing, error) {
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	l := &domain.Listing{Source: Name}
	found := false
	doc.Find(`script[type="application/ld+json"]`).Each(func(_ int, s *goquery.Selection) {
		var g graph
		if json.Unmarshal([]byte(s.Text()), &g) != nil {
			return
		}
		for _, n := range g.Graph {
			switch n.Type {
			case "RealEstateListing":
				found = true
				l.URL, l.Title = n.URL, html.UnescapeString(n.Name)
				if n.FloorSize != nil {
					l.Area = n.FloorSize.Value
				}
				l.Rooms = n.NumberOfRooms
				if n.Address != nil {
					l.Address = n.Address.StreetAddress
					if pc, err := strconv.Atoi(n.Address.PostalCode); err == nil {
						l.District = domain.NormalizePostcode(pc)
					}
				}
				if t, err := time.Parse(time.RFC3339, n.DatePosted); err == nil {
					l.PublishedAt = t
				}
				if l.Description == "" {
					l.Description = extract.StripHTML(n.Description)
				}
			case "Product":
				if n.Offers != nil && n.Offers.Price > 0 {
					l.Price = n.Offers.Price
				}
			}
		}
	})
	if !found {
		return nil, errors.New("immobilienscout24: RealEstateListing JSON-LD not found")
	}
	if m := reExposeID.FindStringSubmatch(l.URL); m != nil {
		l.ExternalID = m[1]
	}
	// The JSON-LD description is cut off; the page has the full text.
	if h, err := doc.Find("#description").First().Html(); err == nil && strings.TrimSpace(h) != "" {
		// Headings come as <b>…</b> directly before <p>, without a break.
		l.Description = extract.StripHTML(reParaOpen.ReplaceAllString(h, "\n$0"))
	}

	doc.Find(`[data-testid="key-facts"] [class^="Label-label-"]`).Each(func(_ int, s *goquery.Selection) {
		applyKeyFact(l, squash(s.Text()), squash(s.Next().Text()))
	})
	var opCosts, opCostsVAT float64
	doc.Find(`[data-testid="costs-row"]`).Each(func(_ int, s *goquery.Selection) {
		label := extract.Fold(squash(s.Children().First().Text()))
		v := extract.MustNumber(s.Children().Last().Text())
		switch label {
		case "kaufpreis":
			if v > 0 {
				l.Price = v
			}
		case "betriebskosten":
			opCosts = v
		case "ust. betriebskosten":
			opCostsVAT = v
		}
	})
	if opCosts > 0 {
		l.OperatingCosts = opCosts + opCostsVAT // gross, like the other portals
	}
	doc.Find(`[class^="FoldingText-text-"]`).EachWithBreak(func(_ int, s *goquery.Selection) bool {
		t := extract.Fold(squash(s.Text()))
		if !strings.HasPrefix(t, "provision") {
			return true
		}
		switch {
		case strings.Contains(t, "provisionsfrei") || strings.Contains(t, "keine") || reZeroPct.MatchString(t):
			l.CommissionFree = domain.Yes
		case reCommissionPct.MatchString(t):
			l.CommissionFree = domain.No
		}
		return false
	})

	doc.Find("h3").Each(func(_ int, h *goquery.Selection) {
		switch squash(h.Text()) {
		case "Merkmale", "Ausstattung":
			for _, t := range leafTexts(h.Parent()) {
				applyFeature(l, t)
			}
		case "Heizung":
			box := h.Next()
			applyHeating(l, leafTexts(box.Children().First()))
			l.EnergyClass = squash(box.Find(`[class^="Indicator-indicator__text"]`).First().Text())
		}
	})

	l.DetailFetched = time.Now()
	extract.Enrich(l)
	return l, nil
}

var (
	reParaOpen      = regexp.MustCompile(`(?i)<p[\s>]`)
	reZeroPct       = regexp.MustCompile(`\b0\s*%`)
	reCommissionPct = regexp.MustCompile(`\b[1-9](?:[.,]\d+)?\s*%`)
)

// leafTexts returns the texts of the spans in sel that have no child elements.
func leafTexts(sel *goquery.Selection) []string {
	var out []string
	sel.Find("span").Each(func(_ int, s *goquery.Selection) {
		if s.Children().Length() > 0 {
			return
		}
		if t := squash(s.Text()); t != "" {
			out = append(out, t)
		}
	})
	return out
}

func applyKeyFact(l *domain.Listing, label, value string) {
	if value == "" || value == "-" {
		return
	}
	v := extract.Fold(value)
	switch extract.Fold(label) {
	case "etage", "stockwerk", "geschoss":
		if n, ok := extract.ParseNumber(value); ok && n >= -2 && n < 40 {
			f := int(n)
			l.Floor = &f
		} else if strings.Contains(v, "erdgeschoss") || v == "eg" || strings.Contains(v, "parterre") {
			z := 0
			l.Floor = &z
		}
	case "baujahr":
		if n, err := strconv.Atoi(strings.TrimSpace(value)); err == nil && n > 1500 && n < 2100 {
			l.YearBuilt = &n
		}
	}
}

var reOutdoorArea = regexp.MustCompile(`(?:balkon|terrasse|loggia|garten)\D*?(\d+(?:,\d+)?)\s*m²`)

// conditions are Merkmale tokens describing the state of the flat.
var conditions = []string{"erstbezug", "neuwertig", "saniert", "teilsaniert", "renoviert", "gepflegt",
	"renovierungsbeduerftig", "sanierungsbeduerftig", "modernisiert"}

func applyFeature(l *domain.Listing, t string) {
	f := extract.Fold(t)
	if m := reOutdoorArea.FindStringSubmatch(f); m != nil {
		// "1 Terrasse 10,61 m²": the area follows the outdoor type.
		l.OutdoorArea += extract.MustNumber(m[1])
	}
	switch {
	case strings.Contains(f, "aufzug") || strings.Contains(f, "lift") || strings.Contains(f, "fahrstuhl"):
		l.Elevator = domain.Yes
	case strings.Contains(f, "dachterrasse"):
		l.AddOutdoorType("Dachterrasse")
	case strings.Contains(f, "terrasse"):
		l.AddOutdoorType("Terrasse")
	case strings.Contains(f, "balkon"):
		l.AddOutdoorType("Balkon")
	case strings.Contains(f, "loggia"):
		l.AddOutdoorType("Loggia")
	case strings.Contains(f, "garten") && !strings.Contains(f, "wintergarten"):
		l.AddOutdoorType("Garten")
	case strings.Contains(f, "garage") || strings.Contains(f, "stellplatz") || strings.Contains(f, "parkplatz"):
		l.Parking = domain.Yes
	case f == "altbau":
		l.BuildingType = domain.Altbau
	case f == "neubau":
		l.BuildingType = domain.Neubau
	case strings.HasPrefix(f, "wohnflaeche"):
		if v := extract.MustNumber(t); v > 0 && l.Area == 0 {
			l.Area = v
		}
	default:
		for _, c := range conditions {
			if f == c && l.Condition == "" {
				l.Condition = t
			}
		}
	}
}

// fuels are Heizung tokens naming the energy source; the others name the
// heating system (Etagenheizung, Fußbodenheizung…).
var fuels = map[string]bool{"gas": true, "erdgas": true, "oel": true, "fernwaerme": true, "elektro": true,
	"strom": true, "pellets": true, "holz": true, "kohle": true, "solar": true, "erdwaerme": true,
	"waermepumpe": true, "luftwaermepumpe": true, "alternativ": true, "biomasse": true, "geothermie": true}

func applyHeating(l *domain.Listing, tokens []string) {
	var systems, fuel []string
	for _, t := range tokens {
		t = strings.Trim(t, ", ")
		if t == "" {
			continue
		}
		if fuels[extract.Fold(t)] {
			fuel = append(fuel, t)
		} else {
			systems = append(systems, t)
		}
	}
	l.Heating = strings.Join(systems, ", ")
	l.Fuel = strings.Join(fuel, ", ")
}

func squash(s string) string { return strings.Join(strings.Fields(s), " ") }
