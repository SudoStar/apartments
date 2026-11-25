package extract

import (
	"testing"

	"apartments/internal/domain"
)

func TestGasHeating(t *testing.T) {
	tests := []struct {
		fuel, heating, text string
		want                domain.Tri
	}{
		// Befeuerungsart beats everything else (derStandard 15261906).
		{"Gas", "", "2021 kam ein neues Brennwertgerät hinzu", domain.Yes},
		{"Gas", "Fernwärme", "", domain.Yes},
		{"Wärmepumpe", "Fußbodenheizung", "Gasetagenheizung entfernt", domain.No},
		{"Öl", "Zentralheizung", "", domain.No},
		{"", "Gasheizung", "", domain.Yes},
		{"", "Gas", "", domain.Yes},
		{"", "Fernwärme", "", domain.No},
		{"", "Luftwärmepumpe", "", domain.No},
		{"", "Solar", "", domain.No},
		{"", "Fernwärme", "Gas-Etagenheizung wurde 2020 ersetzt", domain.No}, // field wins
		{"", "Etagenheizung", "Beheizt wird die Wohnung über eine Gas-Etagenheizung.", domain.Yes},
		{"", "Etagenheizung", "", domain.Unknown},
		{"", "", "neue Gas-Kombitherme in der Küche", domain.Yes},
		{"", "", "Gasetagentherme, Baujahr 2018", domain.Yes},
		{"", "", "Beheizt wird mit Gas.", domain.Yes},
		{"", "", "Heizung: Gas-Zentralheizung", domain.Yes},
		{"", "", "Die Wohnung hat keine Gasheizung, sondern Fernwärme.", domain.No},
		{"", "", "Fernwärmeheizung, Parkettböden", domain.No},
		{"", "", "Beheizung über Fernwärme", domain.No},
		{"", "", "Wärmepumpe und Fußbodenheizung", domain.No},
		{"", "", "Heizungsart: Elektroheizung", domain.No},
		{"", "Zentralheizung", "Außenrollos mit Solar-Antrieb", domain.Unknown},
		// Boilerplate and street names must not count.
		{"", "", "Wir helfen bei der Ummeldung von Strom, Gas oder Fernwärme.", domain.Unknown},
		{"", "", "Traisengasse 5, nahe Gastronomie, Gasherd in der Küche", domain.Unknown},
	}
	for _, tt := range tests {
		l := &domain.Listing{Fuel: tt.fuel, Heating: tt.heating, Description: tt.text}
		if got := GasHeating(l); got != tt.want {
			t.Errorf("GasHeating(fuel=%q, heating=%q, text=%q) = %v, want %v", tt.fuel, tt.heating, tt.text, got, tt.want)
		}
	}
}
