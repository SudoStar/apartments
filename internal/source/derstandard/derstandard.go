// Package derstandard scrapes apartments for sale from immobilien.derstandard.at.
//
// Search pages are server-rendered HTML cards (parsed with goquery); detail
// pages carry a schema.org RealEstateListing JSON-LD block plus a key/value
// metadata list with costs.
package derstandard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	Name            = "derstandard"
	baseURL         = "https://immobilien.derstandard.at"
	defaultMaxPages = 15
)

func init() {
	source.Register(Name, func(f source.Fetcher) source.Source { return &Source{f: f} })
}

// Source implements source.Source for derStandard Immobilien.
type Source struct{ f source.Fetcher }

func (*Source) Name() string  { return Name }
func (*Source) Label() string { return "derStandard" }

// SearchURL builds a search page URL for one district (0 = all of Vienna).
func SearchURL(district, page int) string {
	loc := "wien"
	if d, ok := domain.DistrictByPostcode(district); ok {
		loc = "wien-" + d.Slug
	}
	u := baseURL + "/suche/" + loc + "/kaufen-wohnung"
	if page > 1 {
		u += "?page=" + strconv.Itoa(page)
	}
	return u
}

// Search queries each district separately (the site filters by one location
// per URL) and pages until a page yields no new listings. Requesting a page
// past the last one returns HTTP 404, which also ends the district.
func (s *Source) Search(ctx context.Context, q source.Query, fn source.PageFunc) (source.Stats, error) {
	var st source.Stats
	maxPages := q.MaxPages
	if maxPages <= 0 {
		maxPages = defaultMaxPages
	}
	districts := q.Districts
	if len(districts) == 0 {
		districts = []int{0}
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
			ls, err := ParseSearch(body)
			if err != nil {
				return st, fmt.Errorf("district %d page %d: %w", d, page, err)
			}
			st.Pages++
			var fresh []domain.Listing
			for _, l := range ls {
				if !seen[l.ExternalID] {
					seen[l.ExternalID] = true
					fresh = append(fresh, l)
				}
			}
			if len(fresh) == 0 {
				districtDone = true
				break
			}
			st.Found += len(fresh)
			pageNo++
			if err := fn(pageNo, fresh); err != nil {
				return st, err
			}
		}
		complete = complete && districtDone
		// Estimate the remaining districts from the average so far.
		if rest := len(districts) - i - 1; rest > 0 {
			q.ReportTotal(st.Pages + (st.Pages*rest+i)/(i+1))
		}
	}
	st.Complete = complete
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

var (
	reDetailID = regexp.MustCompile(`^/detail/(\d+)`)
	reZip      = regexp.MustCompile(`\b(1\d{3})\b`)
)

// ErrNoCards means the page contained no recognizable listing cards.
var ErrNoCards = errors.New("derstandard: no listing cards found (layout change or blocked?)")

// ParseSearch parses a search result page. New-build project cards
// ("/gruppe/…") are expanded into their individual units.
func ParseSearch(body []byte) ([]domain.Listing, error) {
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	cards := doc.Find("li.sc-listing-card")
	if cards.Length() == 0 {
		// An empty result page is legitimate (past the last page); only
		// complain if the page doesn't look like a search page at all.
		if doc.Find("form, select").Length() == 0 {
			return nil, ErrNoCards
		}
		return nil, nil
	}
	var out []domain.Listing
	cards.Each(func(_ int, c *goquery.Selection) {
		out = append(out, parseCard(c)...)
	})
	return out, nil
}

func parseCard(c *goquery.Selection) []domain.Listing {
	district := 0
	if m := reZip.FindStringSubmatch(c.Find(".property-address-zip-city").First().Text()); m != nil {
		n, _ := strconv.Atoi(m[1])
		district = domain.NormalizePostcode(n)
	}
	if district == 0 {
		return nil
	}
	address := strings.Trim(strings.TrimSpace(c.Find(".property-address-rest").First().Text()), ", ")
	title := strings.TrimSpace(c.Find("h2.sc-listing-card-title").First().AttrOr("title", ""))
	if title == "" {
		title = squash(c.Find("h2.sc-listing-card-title").First().Text())
	}
	img := c.Find("img").First().AttrOr("src", "")

	// Project cards: one listing per unit row.
	if sub := c.Find(".sc-listing-card-sub-items a[href^='/detail/']"); sub.Length() > 0 {
		var out []domain.Listing
		sub.Each(func(_ int, a *goquery.Selection) {
			m := reDetailID.FindStringSubmatch(a.AttrOr("href", ""))
			if m == nil {
				return
			}
			l := domain.Listing{
				Source: Name, ExternalID: m[1], URL: baseURL + "/detail/" + m[1],
				Title: title, District: district, Address: address, ImageURL: img, Project: true,
				BuildingType: domain.Neubau,
			}
			a.Find(".sc-listing-card-sub-item > div").Each(func(_ int, d *goquery.Selection) {
				applyFact(&l, squash(d.Text()))
			})
			extract.Enrich(&l)
			out = append(out, l)
		})
		return out
	}

	href := c.Find("a.sc-listing-card-title-stretched-link").First().AttrOr("href", "")
	m := reDetailID.FindStringSubmatch(href)
	if m == nil {
		return nil
	}
	l := domain.Listing{
		Source: Name, ExternalID: m[1], URL: baseURL + "/detail/" + m[1],
		Title: title, District: district, Address: address, ImageURL: img,
	}
	// The footer is rendered twice (mobile/desktop); the first copy suffices.
	c.Find(".sc-listing-card-footer").First().Find(".sc-listing-card-footer-item").Each(func(_ int, d *goquery.Selection) {
		applyFact(&l, squash(d.Text()))
	})
	l.Price = extract.MustNumber(c.Find(".sc-listing-card-footer-item-main").First().Text())
	extract.Enrich(&l)
	return []domain.Listing{l}
}

// applyFact interprets one short card fact such as "46,72 m²", "2 Zimmer",
// "€ 366.000" or "Freifläche".
func applyFact(l *domain.Listing, s string) {
	switch {
	case strings.HasSuffix(s, "m²") && !strings.HasPrefix(s, "ab "):
		l.Area = extract.MustNumber(s)
	case strings.HasSuffix(s, "Zimmer") && !strings.HasPrefix(s, "ab "):
		l.Rooms = extract.MustNumber(s)
	case strings.HasPrefix(s, "€"):
		l.Price = extract.MustNumber(s)
	case s == "Freifläche":
		l.Outdoor = domain.Yes
	}
}

func squash(s string) string { return strings.Join(strings.Fields(s), " ") }

// jsonLD is the subset of schema.org RealEstateListing used by the site.
type jsonLD struct {
	Identifier  string `json:"identifier"`
	URL         string `json:"url"`
	Name        string `json:"name"`
	Description string `json:"description"`
	DatePosted  string `json:"datePosted"`
	MainEntity  struct {
		Address struct {
			StreetAddress string `json:"streetAddress"`
			PostalCode    string `json:"postalCode"`
		} `json:"address"`
		AmenityFeature []struct {
			Name  string `json:"name"`
			Value any    `json:"value"`
		} `json:"amenityFeature"`
		AdditionalProperty []struct {
			Name  string `json:"name"`
			Value any    `json:"value"`
		} `json:"additionalProperty"`
		FloorSize struct {
			Value float64 `json:"value"`
		} `json:"floorSize"`
		NumberOfRooms float64 `json:"numberOfRooms"`
		Geo           *struct {
			Latitude  float64 `json:"latitude"`
			Longitude float64 `json:"longitude"`
		} `json:"geo"`
	} `json:"mainEntity"`
	Offers struct {
		Price float64 `json:"price"`
	} `json:"offers"`
}

// ParseDetail parses a detail page.
func ParseDetail(body []byte) (*domain.Listing, error) {
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	raw := doc.Find(`script#realEstateListingJsonLd`).First().Text()
	if raw == "" {
		doc.Find(`script[type="application/ld+json"]`).EachWithBreak(func(_ int, s *goquery.Selection) bool {
			if strings.Contains(s.Text(), "RealEstateListing") {
				raw = s.Text()
				return false
			}
			return true
		})
	}
	if raw == "" {
		return nil, errors.New("derstandard: RealEstateListing JSON-LD not found")
	}
	var ld jsonLD
	if err := json.Unmarshal([]byte(raw), &ld); err != nil {
		return nil, fmt.Errorf("derstandard: decode JSON-LD: %w", err)
	}
	me := &ld.MainEntity
	l := &domain.Listing{
		Source:      Name,
		ExternalID:  ld.Identifier,
		URL:         ld.URL,
		Title:       ld.Name,
		Description: strings.TrimSpace(ld.Description),
		Price:       ld.Offers.Price,
		Area:        me.FloorSize.Value,
		Rooms:       me.NumberOfRooms,
		Address:     me.Address.StreetAddress,
	}
	if n, err := strconv.Atoi(me.Address.PostalCode); err == nil {
		l.District = domain.NormalizePostcode(n)
	}
	if me.Geo != nil {
		l.Lat, l.Lon = me.Geo.Latitude, me.Geo.Longitude
	}
	if t, err := time.Parse(time.RFC3339, ld.DatePosted); err == nil {
		l.PublishedAt = t
	}
	for _, a := range me.AmenityFeature {
		if b, ok := a.Value.(bool); ok && !b {
			continue
		}
		applyAmenity(l, a.Name)
	}
	for _, p := range me.AdditionalProperty {
		applyProperty(l, p.Name, fmt.Sprint(p.Value))
	}
	doc.Find("li.sc-metadata-item").Each(func(_ int, li *goquery.Selection) {
		label := squash(li.Find(".sc-metadata-label").First().Text())
		value := squash(li.Find(".sc-metadata-value").First().Text())
		if label != "" {
			applyProperty(l, label, value)
		}
	})
	l.DetailFetched = time.Now()
	extract.Enrich(l)
	return l, nil
}

func applyAmenity(l *domain.Listing, name string) {
	n := extract.Fold(name)
	switch {
	case strings.Contains(n, "fahrstuhl") || strings.Contains(n, "lift") || strings.Contains(n, "aufzug"):
		l.Elevator = domain.Yes
	case strings.Contains(n, "dachterrasse"):
		l.AddOutdoorType("Dachterrasse")
	case strings.Contains(n, "terrasse"):
		l.AddOutdoorType("Terrasse")
	case strings.Contains(n, "balkon"):
		l.AddOutdoorType("Balkon")
	case strings.Contains(n, "loggia"):
		l.AddOutdoorType("Loggia")
	case strings.Contains(n, "garten"):
		l.AddOutdoorType("Garten")
	case strings.Contains(n, "garage") || strings.Contains(n, "stellplatz") || strings.Contains(n, "parkplatz"):
		l.Parking = domain.Yes
	}
}

func applyProperty(l *domain.Listing, label, value string) {
	if value == "" || value == "<nil>" {
		return
	}
	lb := extract.Fold(label)
	switch {
	case lb == "bauart":
		switch {
		case strings.Contains(value, "Altbau"):
			l.BuildingType = domain.Altbau
		case strings.Contains(value, "Neubau"):
			l.BuildingType = domain.Neubau
		}
	case strings.HasPrefix(lb, "baujahr"):
		if n, err := strconv.Atoi(strings.TrimSpace(value)); err == nil && n > 1500 && n < 2100 {
			l.YearBuilt = &n
		}
	case strings.HasPrefix(lb, "betriebskosten"):
		// Prefer the gross (brutto) figure if both are present.
		if v := extract.MustNumber(value); v > 0 && (l.OperatingCosts == 0 || strings.Contains(lb, "brutto")) {
			l.OperatingCosts = v
		}
	case lb == "heizungsart" || lb == "heizung":
		l.Heating = value
	case lb == "befeuerungsart" || lb == "befeuerung" || lb == "energietraeger":
		if v := extract.Fold(value); v != "keine angabe" {
			l.Fuel = value
		}
	case strings.HasPrefix(lb, "heizwaermebedarf (hwb) klasse"):
		l.EnergyClass = value
	case lb == "stockwerk" || lb == "etage" || lb == "geschoss":
		if n, ok := extract.ParseNumber(value); ok && n >= -2 && n < 40 {
			f := int(n)
			l.Floor = &f
		} else if strings.Contains(extract.Fold(value), "erdgeschoss") {
			z := 0
			l.Floor = &z
		}
	case lb == "zustand":
		l.Condition = value
	case strings.HasPrefix(lb, "provision"):
		v := extract.Fold(value)
		if strings.Contains(v, "provisionsfrei") || strings.Contains(v, "keine") || extract.MustNumber(value) == 0 {
			l.CommissionFree = domain.Yes
		} else {
			l.CommissionFree = domain.No
		}
	case lb == "nutzflaeche" || lb == "wohnflaeche":
		if v := extract.MustNumber(value); v > 0 && l.Area == 0 {
			l.Area = v
		}
	case lb == "kaufpreis":
		if v := extract.MustNumber(value); v > 0 && l.Price == 0 {
			l.Price = v
		}
	}
}
