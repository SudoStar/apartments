package extract

import (
	"regexp"

	"apartments/internal/domain"
)

// Patterns run on Fold-ed text. Bare "gas" is not enough: most mentions are
// boilerplate like "Ummeldung von Strom, Gas" or street names ("…gasse").
var (
	reGasHeating = regexp.MustCompile(
		`\bgas[- ]?(etagen[- ]?|zentral|hauszentral|kombi[- ]?|brennwert)?(heiz|therme|kessel)` +
			`|\b(beheizt|beheizung|heizt|geheizt|heizung|heizungsart)\b[^.;\n]{0,30}\b(gas|erdgas)\b`)
	reNoGasHeating = regexp.MustCompile(`\b(kein|keine|keinen|ohne|statt|anstelle)\s+(einer\s+|einem\s+)?gas|gasfrei`)
	// Energy sources other than gas. Bare "fernwärme" is too often boilerplate
	// ("Strom, Gas oder Fernwärme"), so it needs a heating context.
	reOtherHeating = regexp.MustCompile(
		`fernwaerme(heizung|anschluss|netz|versorg)` +
			`|\b(beheizt|beheizung|heizt|geheizt|heizung)\b[^.;\n]{0,30}fernwaerme` +
			`|waermepumpe|erdwaerme|geotherm|pellet|solarthermie|solarheiz|infrarotheiz|elektroheiz|stromheiz|nachtspeicher|oelheiz|holzheiz`)
)

// GasHeating reports whether the listing is heated with gas. A stated fuel
// (Befeuerungsart) decides; otherwise the heating field is used, which
// usually names the system (Etagenheizung, Zentralheizung) and not the fuel,
// in which case the text decides. Unknown means none of them names the fuel.
func GasHeating(l *domain.Listing) domain.Tri {
	if f := Fold(l.Fuel); f != "" {
		// A stated fuel other than gas ("Öl", "Wärmepumpe", "Alternativ") is No.
		return domain.TriOf(reGasField.MatchString(f))
	}
	if h := Fold(l.Heating); h != "" {
		switch {
		case reGasHeating.MatchString(h) || reGasField.MatchString(h):
			return domain.Yes
		case reOtherField.MatchString(h):
			return domain.No
		}
	}
	t := Fold(l.Text())
	switch {
	case reNoGasHeating.MatchString(t):
		return domain.No
	case reGasHeating.MatchString(t):
		return domain.Yes
	case reOtherHeating.MatchString(t):
		return domain.No
	}
	return domain.Unknown
}

// The heating field is short and has no boilerplate, so plain words suffice.
var (
	reGasField   = regexp.MustCompile(`\b(erd)?gas\b`)
	reOtherField = regexp.MustCompile(`fernwaerme|waermepumpe|erdwaerme|geotherm|solar|pellet|elektro|strom|infrarot|oel|holz`)
)
