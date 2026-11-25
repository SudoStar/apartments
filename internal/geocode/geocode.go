// Package geocode turns Vienna street addresses into coordinates using the
// City of Vienna's open address service (data.wien.gv.at, OGD, CC BY 4.0).
//
// Listings often give only a street ("Kliebergasse") or a street and house
// number ("Diehlgasse 42/23"). House numbers resolve exactly; a bare street
// resolves to the middle of the street, which is only accepted when the
// street is short enough for that to be meaningful.
package geocode

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"apartments/internal/transit"
)

// Precision of a geocoded location.
const (
	Portal  = "portal"  // coordinates supplied by the listing portal
	Address = "address" // street and house number
	Street  = "street"  // middle of the street
)

// MaxStreetUncertainty: a bare street is accepted only if its extent (half
// the bounding-box diagonal) is at most this many metres.
const MaxStreetUncertainty = 500.0

const endpoint = "https://data.wien.gv.at/daten/OGDAddressService.svc/GetAddressInfo"

// Fetcher retrieves a URL (httpx.Client).
type Fetcher interface {
	Get(ctx context.Context, url string) ([]byte, error)
}

// Result is a resolved location.
type Result struct {
	Lat, Lon    float64
	Precision   string  // Address or Street
	Uncertainty float64 // metres
}

var (
	reDoor      = regexp.MustCompile(`^(.*?\d+[a-zA-Z]?)\s*(?:[/-].*)?$`) // "Diehlgasse 42/23" → "Diehlgasse 42"
	reHouseNo   = regexp.MustCompile(`^(.*\D)\s+(\d+[a-zA-Z]?)$`)
	reStreetish = regexp.MustCompile(`(?i)(gasse|straße|strasse|str\.|platz|weg|allee|ring|gürtel|kai|zeile|promenade|lände|steig|markt|brücke|hof|park|berg|graben|damm|ufer|steg|siedlung|anger|zeile)\b`)
)

// Query normalizes a listing address into a geocoder query: the first
// comma-separated part, without door/stair numbers. ok is false when the
// address doesn't look like a street ("Wien, 05. Bezirk, Margareten").
func Query(address string) (q string, ok bool) {
	q = strings.TrimSpace(strings.SplitN(address, ",", 2)[0])
	if m := reDoor.FindStringSubmatch(q); m != nil {
		q = m[1]
	}
	q = strings.Join(strings.Fields(q), " ")
	if q == "" || strings.Contains(strings.ToLower(q), "bezirk") || !reStreetish.MatchString(q) {
		return "", false
	}
	return q, true
}

// Lookup resolves an address query (see Query) in the given district
// (postcode, e.g. 1050). found is false when nothing matched precisely enough.
func Lookup(ctx context.Context, f Fetcher, query string, district int) (res Result, found bool, err error) {
	u := endpoint + "?" + url.Values{"Address": {query}, "crs": {"EPSG:4326"}}.Encode()
	body, err := f.Get(ctx, u)
	if err != nil {
		return res, false, err
	}
	if res, found = parse(body, query, district); found {
		return res, true, nil
	}
	// An unknown house number yields only fuzzy matches: retry the bare street.
	if m := reHouseNo.FindStringSubmatch(query); m != nil {
		return Lookup(ctx, f, strings.TrimSpace(m[1]), district)
	}
	return res, false, nil
}

type featureCollection struct {
	Features []struct {
		Geometry struct {
			Coordinates []float64 `json:"coordinates"`
		} `json:"geometry"`
		BBox       []float64 `json:"bbox"`
		Properties struct {
			Kategorie    string `json:"Kategorie"`
			Bezirk       string `json:"Bezirk"`
			StreetName   string `json:"StreetName"`
			StreetNumber string `json:"StreetNumber"`
		} `json:"properties"`
	} `json:"features"`
}

func parse(body []byte, query string, district int) (Result, bool) {
	var fc featureCollection
	if err := json.Unmarshal(body, &fc); err != nil {
		return Result{}, false
	}
	street, number := query, ""
	if m := reHouseNo.FindStringSubmatch(query); m != nil {
		street, number = m[1], m[2]
	}
	for _, f := range fc.Features {
		p := f.Properties
		if len(f.Geometry.Coordinates) != 2 || !normEqual(p.StreetName, street) || !inDistrict(p.Bezirk, district) {
			continue
		}
		lon, lat := f.Geometry.Coordinates[0], f.Geometry.Coordinates[1]
		switch {
		case p.Kategorie == "Adresse" && number != "" && strings.EqualFold(p.StreetNumber, number):
			return Result{Lat: lat, Lon: lon, Precision: Address}, true
		case p.Kategorie == "Strassenname":
			unc := 0.0
			if len(f.BBox) == 4 {
				unc = transit.Distance(f.BBox[1], f.BBox[0], f.BBox[3], f.BBox[2]) / 2
			}
			if unc > MaxStreetUncertainty {
				continue
			}
			return Result{Lat: lat, Lon: lon, Precision: Street, Uncertainty: math.Round(unc)}, true
		}
	}
	return Result{}, false
}

func normEqual(a, b string) bool { return normStreet(a) == normStreet(b) }

func normStreet(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.NewReplacer("ß", "ss", "str.", "strasse", "-", " ").Replace(s)
	return strings.Join(strings.Fields(s), " ")
}

// inDistrict checks "4, 10" against postcode 1040. Unknown district accepts any.
func inDistrict(bezirk string, postcode int) bool {
	if postcode == 0 {
		return true
	}
	want := (postcode / 10) % 100
	for b := range strings.SplitSeq(bezirk, ",") {
		if n, err := strconv.Atoi(strings.TrimSpace(b)); err == nil && n == want {
			return true
		}
	}
	return false
}

// CacheKey identifies a lookup for caching.
func CacheKey(query string, district int) string {
	return fmt.Sprintf("%d|%s", district, normStreet(query))
}
