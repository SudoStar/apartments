package domain

import "fmt"

// District describes one of Vienna's 23 districts (Bezirke).
type District struct {
	Number   int    // 1..23
	Postcode int    // 1010..1230
	Name     string // official name
	Slug     string // URL slug used by derStandard (e.g. "rudolfsheim-fuenfhaus")
}

// Districts lists all Vienna districts in order.
var Districts = []District{
	{1, 1010, "Innere Stadt", "innere-stadt"},
	{2, 1020, "Leopoldstadt", "leopoldstadt"},
	{3, 1030, "Landstraße", "landstrasse"},
	{4, 1040, "Wieden", "wieden"},
	{5, 1050, "Margareten", "margareten"},
	{6, 1060, "Mariahilf", "mariahilf"},
	{7, 1070, "Neubau", "neubau"},
	{8, 1080, "Josefstadt", "josefstadt"},
	{9, 1090, "Alsergrund", "alsergrund"},
	{10, 1100, "Favoriten", "favoriten"},
	{11, 1110, "Simmering", "simmering"},
	{12, 1120, "Meidling", "meidling"},
	{13, 1130, "Hietzing", "hietzing"},
	{14, 1140, "Penzing", "penzing"},
	{15, 1150, "Rudolfsheim-Fünfhaus", "rudolfsheim-fuenfhaus"},
	{16, 1160, "Ottakring", "ottakring"},
	{17, 1170, "Hernals", "hernals"},
	{18, 1180, "Währing", "waehring"},
	{19, 1190, "Döbling", "doebling"},
	{20, 1200, "Brigittenau", "brigittenau"},
	{21, 1210, "Floridsdorf", "floridsdorf"},
	{22, 1220, "Donaustadt", "donaustadt"},
	{23, 1230, "Liesing", "liesing"},
}

// DistrictByPostcode returns the district for a Vienna postcode.
// Postcodes with non-zero last digit (e.g. 1031) do not exist for Vienna,
// but some listings use them; they are mapped to their district.
func DistrictByPostcode(pc int) (District, bool) {
	if pc < 1010 || pc > 1239 {
		return District{}, false
	}
	n := (pc - 1000) / 10
	if n < 1 || n > 23 {
		return District{}, false
	}
	return Districts[n-1], true
}

// NormalizePostcode maps any Vienna postcode to its canonical district postcode
// (e.g. 1031 → 1030). It returns 0 for non-Vienna postcodes.
func NormalizePostcode(pc int) int {
	d, ok := DistrictByPostcode(pc)
	if !ok {
		return 0
	}
	return d.Postcode
}

// DistrictLabel returns a human-friendly label such as "1030 Landstraße".
func DistrictLabel(pc int) string {
	d, ok := DistrictByPostcode(pc)
	if !ok {
		if pc == 0 {
			return "?"
		}
		return fmt.Sprint(pc)
	}
	return fmt.Sprintf("%d %s", d.Postcode, d.Name)
}
