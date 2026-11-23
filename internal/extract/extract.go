// Package extract derives structured features from free-text listing
// descriptions (German) and parses locale-formatted numbers.
package extract

import (
	"regexp"
	"strconv"
	"strings"

	"apartments/internal/domain"
)

var foldReplacer = strings.NewReplacer("ä", "ae", "ö", "oe", "ü", "ue", "ß", "ss", " ", " ")

// Fold lower-cases s and folds German umlauts so that "Aufzug"/"aufzug" and
// "Fernwärme"/"Fernwaerme" compare equal.
func Fold(s string) string { return foldReplacer.Replace(strings.ToLower(s)) }

// Contains reports whether text contains keyword, ignoring case and umlaut spelling.
func Contains(text, keyword string) bool {
	return strings.Contains(Fold(text), Fold(keyword))
}

// ContainsAny returns the first keyword contained in text, or "".
func ContainsAny(text string, keywords []string) string {
	ft := Fold(text)
	for _, k := range keywords {
		if k = strings.TrimSpace(k); k != "" && strings.Contains(ft, Fold(k)) {
			return k
		}
	}
	return ""
}

var numRe = regexp.MustCompile(`-?\d[\d.,']*`)

// ParseNumber parses numbers as they appear on Austrian sites:
// "1.234,56", "342,63", "652500.0", "€ 652.500", "6155.66", "1'200".
// It returns false if no number is found.
func ParseNumber(s string) (float64, bool) {
	m := numRe.FindString(s)
	if m == "" {
		return 0, false
	}
	m = strings.ReplaceAll(m, "'", "")
	m = strings.TrimRight(m, ".,")
	switch {
	case strings.Contains(m, ","):
		// German format: '.' thousands, ',' decimal.
		m = strings.ReplaceAll(m, ".", "")
		m = strings.Replace(m, ",", ".", 1)
		m = strings.ReplaceAll(m, ",", "")
	case strings.Count(m, ".") > 1:
		m = strings.ReplaceAll(m, ".", "")
	case strings.Contains(m, "."):
		// A single dot followed by exactly three digits is a thousands separator.
		if i := strings.LastIndexByte(m, '.'); len(m)-i-1 == 3 {
			m = strings.ReplaceAll(m, ".", "")
		}
	}
	f, err := strconv.ParseFloat(m, 64)
	return f, err == nil
}

// MustNumber is ParseNumber returning 0 on failure.
func MustNumber(s string) float64 {
	f, _ := ParseNumber(s)
	return f
}

var (
	reNoElevator = regexp.MustCompile(`\b(kein|keinen|ohne)\s+(personen)?(lift|aufzug|fahrstuhl)`)
	reElevator   = regexp.MustCompile(`\b(lift|aufzug|fahrstuhl|personenaufzug|liftstock)`)
	reCommFree   = regexp.MustCompile(`provisionsfrei|keine\s+(kaeufer)?provision|ohne\s+(kaeufer)?provision|provision\s*:?\s*(keine|0\s*%)`)
	reCommission = regexp.MustCompile(`provision[^.\n%]{0,40}?\b[1-9](?:[.,]\d+)?\s*%`)
	reNotRented  = regexp.MustCompile(`unvermietet|nicht\s+vermietet|bestandfrei|bezugsfrei|bestandsfrei`)
	reRented     = regexp.MustCompile(`(derzeit|aktuell|befristet|unbefristet|ist|bereits)\s+vermietet|vermietete\s+(wohnung|anlage)|mieteinnahmen|bestandsvertrag|mietvertrag\s+bis`)
	reLeasehold  = regexp.MustCompile(`baurecht`)
	reParking    = regexp.MustCompile(`tiefgarage|garagenplatz|garagenstellplatz|stellplatz|kfz-platz|parkplatz`)
	// "3. Stock", "im 1. Liftstock", "6. Etage", "2.OG" — the dot is required so
	// that "Anzahl Etagen: 12" or "12 Etagen" does not match.
	reFloorNum    = regexp.MustCompile(`\b(\d{1,2})\.\s*(stock|stockwerk|og\b|obergeschoss|etage\b|liftstock)`)
	reGroundFloor = regexp.MustCompile(`\berdgeschoss|\beg[- ]wohnung|hochparterre|im\s+eg\b|gartengeschoss`)
	reYearBuilt   = regexp.MustCompile(`baujahr\s*:?\s*(?:ca\.?\s*)?(1[6-9]\d\d|20\d\d)`)
	reOpCosts     = regexp.MustCompile(`betriebskosten[^\d\n]{0,40}?(\d[\d.,]*)`)
	reAltbau      = regexp.MustCompile(`altbau|gruenderzeit|jahrhundertwende`)
	reNeubau      = regexp.MustCompile(`neubauprojekt|neubauwohnung|erstbezug|neu\s+errichtet`)
	outdoorTerms  = []struct {
		re   *regexp.Regexp
		name string
	}{
		{regexp.MustCompile(`dachterrasse`), "Dachterrasse"},
		{regexp.MustCompile(`terrasse`), "Terrasse"},
		{regexp.MustCompile(`balkon`), "Balkon"},
		{regexp.MustCompile(`loggia`), "Loggia"},
		{regexp.MustCompile(`eigengarten|privatgarten|gartenwohnung|\bgarten(anteil|nutzung|flaeche)?\b`), "Garten"},
	}
	reNoOutdoor = regexp.MustCompile(`(kein|keinen|ohne)\s+(balkon|freiflaeche|aussenflaeche)`)
)

// Enrich fills unknown fields of l from its title and description.
// Values already set by structured portal data are never overwritten.
func Enrich(l *domain.Listing) {
	t := Fold(l.Text())

	if l.Elevator == domain.Unknown {
		switch {
		case reNoElevator.MatchString(t):
			l.Elevator = domain.No
		case reElevator.MatchString(t):
			l.Elevator = domain.Yes
		}
	}
	if l.CommissionFree == domain.Unknown {
		switch {
		case reCommFree.MatchString(t):
			l.CommissionFree = domain.Yes
		case reCommission.MatchString(t):
			l.CommissionFree = domain.No
		}
	}
	if l.Rented == domain.Unknown {
		switch {
		case reNotRented.MatchString(t):
			l.Rented = domain.No
		case reRented.MatchString(t):
			l.Rented = domain.Yes
		}
	}
	if l.Leasehold == domain.Unknown && reLeasehold.MatchString(t) {
		l.Leasehold = domain.Yes
	}
	if l.Parking == domain.Unknown && reParking.MatchString(t) {
		l.Parking = domain.Yes
	}
	if l.Outdoor != domain.Yes {
		for _, o := range outdoorTerms {
			if o.re.MatchString(t) {
				l.AddOutdoorType(o.name)
			}
		}
		if l.Outdoor == domain.Unknown && reNoOutdoor.MatchString(t) {
			l.Outdoor = domain.No
		}
	}
	if l.Floor == nil {
		if m := reFloorNum.FindStringSubmatch(t); m != nil {
			if n, err := strconv.Atoi(m[1]); err == nil && n <= 30 {
				l.Floor = &n
			}
		} else if reGroundFloor.MatchString(t) {
			zero := 0
			l.Floor = &zero
		}
	}
	if l.YearBuilt == nil {
		if m := reYearBuilt.FindStringSubmatch(t); m != nil {
			y, _ := strconv.Atoi(m[1])
			l.YearBuilt = &y
		}
	}
	if l.OperatingCosts == 0 {
		if m := reOpCosts.FindStringSubmatch(t); m != nil {
			if v, ok := ParseNumber(m[1]); ok && v >= 20 && v <= 3000 {
				l.OperatingCosts = v
			}
		}
	}
	if l.BuildingType == "" {
		switch {
		case reAltbau.MatchString(t):
			l.BuildingType = domain.Altbau
		case reNeubau.MatchString(t):
			l.BuildingType = domain.Neubau
		}
	}
	if l.BuildingType == "" && l.YearBuilt != nil {
		if *l.YearBuilt < 1945 {
			l.BuildingType = domain.Altbau
		} else {
			l.BuildingType = domain.Neubau
		}
	}
}
