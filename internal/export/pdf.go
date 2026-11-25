// Package export renders ranked results as a printable PDF report.
package export

import (
	"fmt"
	"io"
	"math"
	"strings"
	"time"
	"unicode"

	"github.com/go-pdf/fpdf"

	"apartments/internal/app"
	"apartments/internal/domain"
	"apartments/internal/filter"
	"apartments/internal/transit"
)

// Report is the input for a PDF export.
type Report struct {
	Profile      string
	Criteria     *filter.Profile
	Results      []app.Scored // already ranked; all are rendered
	Matching     int          // total listings passing the profile
	Generated    time.Time
	MarketWindow int // days
}

// Layout (A4 portrait, mm).
const (
	pageW, pageH = 210.0, 297.0
	margin       = 15.0
	contentW     = pageW - 2*margin
	blockMinH    = 62.0 // keep a listing block together if it would start this close to the bottom
)

type rgb struct{ r, g, b int }

var (
	colInk     = rgb{29, 28, 26}
	colMuted   = rgb{107, 104, 96}
	colLine    = rgb{227, 224, 216}
	colAccent  = rgb{179, 38, 30}
	colGood    = rgb{31, 122, 77}
	colGoodBg  = rgb{227, 243, 234}
	colBad     = rgb{163, 58, 43}
	colBadBg   = rgb{249, 229, 225}
	colNeutral = rgb{236, 235, 230}
	colWarn    = rgb{138, 97, 0}
)

type writer struct {
	pdf *fpdf.Fpdf
	tr  func(string) string
}

// WritePDF renders the report to w.
func WritePDF(w io.Writer, rep Report) error {
	pdf := fpdf.New("P", "mm", "A4", "")
	pdf.SetMargins(margin, margin, margin)
	pdf.SetAutoPageBreak(true, margin+6)
	pdf.SetTitle("Top apartments - profile "+rep.Profile, true)
	pdf.SetCreator("apartments", true)
	pw := &writer{pdf: pdf, tr: pdf.UnicodeTranslatorFromDescriptor("")}

	pdf.SetFooterFunc(func() {
		pdf.SetY(-margin)
		pw.font("", 8, colMuted)
		pdf.CellFormat(contentW/2, 5, pw.t("Wohnungssuche Wien · "+rep.Generated.Format("02.01.2006 15:04")), "", 0, "L", false, 0, "")
		pdf.CellFormat(contentW/2, 5, fmt.Sprintf("Seite %d/{nb}", pdf.PageNo()), "", 0, "R", false, 0, "")
	})
	pdf.AliasNbPages("{nb}")
	pdf.AddPage()
	pw.header(rep)
	for i, s := range rep.Results {
		if pdf.GetY()+blockMinH > pageH-margin-6 {
			pdf.AddPage()
		}
		pw.listing(i+1, s, rep.MarketWindow)
	}
	if len(rep.Results) == 0 {
		pw.font("", 11, colMuted)
		pdf.MultiCell(contentW, 6, pw.t("No listings match this profile yet."), "", "L", false)
	}
	pw.notes()
	return pdf.Output(w)
}

func (w *writer) font(style string, size float64, c rgb) {
	w.pdf.SetFont("Helvetica", style, size)
	w.pdf.SetTextColor(c.r, c.g, c.b)
}

func (w *writer) fill(c rgb) { w.pdf.SetFillColor(c.r, c.g, c.b) }

// t converts UTF-8 to the PDF's cp1252 core-font encoding, replacing
// characters cp1252 lacks instead of rendering them as dots.
func (w *writer) t(s string) string { return w.tr(sanitize(s)) }

var symbolReplacer = strings.NewReplacer(
	"≥", ">=", "≤", "<=", "↓", "-", "↑", "+", "→", "->", "✕", "x", "✓", "OK",
	" ", " ", " ", " ", " ", " ", "\u200b", "", "−", "-", "★", "*", "•", "·",
)

func sanitize(s string) string {
	s = symbolReplacer.Replace(s)
	var b strings.Builder
	for _, r := range s {
		switch {
		case r < 0x80, r <= 0xFF && unicode.IsPrint(r):
			b.WriteRune(r)
		case strings.ContainsRune("€‚ƒ„…†‡ˆ‰Š‹ŒŽ‘’“”–—˜™š›œžŸ", r):
			b.WriteRune(r) // the cp1252 extras
		case unicode.IsLetter(r):
			b.WriteRune(r) // likely untranslatable, becomes '.', but rare
		default:
			// emoji, arrows, box drawing …: drop
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func (w *writer) header(rep Report) {
	pdf := w.pdf
	// Small red-white-red mark.
	for i, c := range []rgb{colAccent, {255, 255, 255}, colAccent} {
		w.fill(c)
		pdf.Rect(margin, margin+float64(i)*2, 6, 2, "F")
	}
	pdf.SetDrawColor(colLine.r, colLine.g, colLine.b)
	pdf.Rect(margin, margin, 6, 6, "D")
	pdf.SetXY(margin+9, margin-1)
	w.font("B", 18, colInk)
	pdf.CellFormat(contentW-9, 8, w.t(fmt.Sprintf("Top %d Wohnungen · Profil „%s“", len(rep.Results), rep.Profile)), "", 1, "L", false, 0, "")
	pdf.SetX(margin + 9)
	w.font("", 9.5, colMuted)
	pdf.CellFormat(contentW-9, 5, w.t(fmt.Sprintf("Erstellt am %s · %d passende Inserate, sortiert nach Score",
		rep.Generated.Format("02.01.2006 um 15:04"), rep.Matching)), "", 1, "L", false, 0, "")
	pdf.Ln(2)

	if p := rep.Criteria; p != nil {
		w.font("", 9, colInk)
		pdf.MultiCell(contentW, 4.6, w.t("Harte Filter: "+hardSummary(&p.Hard)), "", "L", false)
		if s := softSummary(&p.Soft); s != "" {
			w.font("", 9, colMuted)
			pdf.MultiCell(contentW, 4.6, w.t("Gewichtung: "+s), "", "L", false)
		}
	}
	pdf.Ln(3)
	w.rule()
}

func (w *writer) rule() {
	pdf := w.pdf
	pdf.SetDrawColor(colLine.r, colLine.g, colLine.b)
	pdf.SetLineWidth(0.3)
	y := pdf.GetY()
	pdf.Line(margin, y, pageW-margin, y)
	pdf.Ln(4)
}

func (w *writer) listing(rank int, s app.Scored, window int) {
	pdf := w.pdf
	l := s.L
	top := pdf.GetY()

	// Rank + score column.
	w.fill(colAccent)
	pdf.RoundedRect(margin, top, 16, 16, 2, "1234", "F")
	pdf.SetXY(margin, top+1.5)
	w.font("B", 15, rgb{255, 255, 255})
	pdf.CellFormat(16, 7, fmt.Sprintf("%d", rank), "", 2, "C", false, 0, "")
	w.font("", 7, rgb{255, 255, 255})
	pdf.CellFormat(16, 5, "Rang", "", 0, "C", false, 0, "")

	pdf.SetXY(margin, top+18)
	w.font("B", 14, colInk)
	pdf.CellFormat(16, 6, fmt.Sprintf("%.0f", s.Result.Score), "", 2, "C", false, 0, "")
	w.font("", 7, colMuted)
	pdf.CellFormat(16, 3.5, "Score", "", 2, "C", false, 0, "")
	w.fill(colNeutral)
	pdf.Rect(margin+2, top+28.5, 12, 1.4, "F")
	w.fill(colAccent)
	pdf.Rect(margin+2, top+28.5, 12*math.Max(0, math.Min(1, s.Result.Score/100)), 1.4, "F")

	// Main column.
	x := margin + 21
	colW := contentW - 21
	priceW := 48.0
	pdf.SetXY(x, top)
	w.font("B", 11.5, colInk)
	pdf.MultiCell(colW-priceW-3, 5.2, w.t(truncate(l.Title, 140)), "", "L", false)
	titleBottom := pdf.GetY()

	// Price box (top right).
	pdf.SetXY(pageW-margin-priceW, top)
	w.font("B", 13, colInk)
	pdf.CellFormat(priceW, 6, w.t(eur(l.Price)), "", 2, "R", false, 0, "")
	w.font("", 8.5, colMuted)
	pdf.CellFormat(priceW, 4.5, w.t(eur(l.PricePerM2())+"/m²"), "", 2, "R", false, 0, "")
	pdf.Ln(1)
	pdf.SetX(pageW - margin - priceW)
	w.marketBadge(s, priceW)

	pdf.SetXY(x, math.Max(titleBottom, top+5)+1)
	w.font("", 9, colMuted)
	loc := domain.DistrictLabel(l.District)
	if l.Address != "" {
		loc += " · " + l.Address
	}
	pdf.MultiCell(colW-priceW-3, 4.4, w.t(loc), "", "L", false)
	pdf.SetY(math.Max(pdf.GetY(), top+17) + 1.5)

	// Facts grid (2 columns).
	facts := factList(l)
	half := (len(facts) + 1) / 2
	gridY := pdf.GetY()
	labelW, valW := 25.0, colW/2-25
	for i, f := range facts {
		col, row := i/half, i%half
		pdf.SetXY(x+float64(col)*colW/2, gridY+float64(row)*4.6)
		w.font("", 8.5, colMuted)
		pdf.CellFormat(labelW, 4.6, w.t(f[0]), "", 0, "L", false, 0, "")
		w.font("", 8.5, colInk)
		pdf.CellFormat(valW, 4.6, w.t(truncate(f[1], 48)), "", 0, "L", false, 0, "")
	}
	pdf.SetXY(x, gridY+float64(half)*4.6+2)

	// Market explanation.
	if s.Cmp.OK {
		w.font("", 8.5, colMuted)
		pdf.MultiCell(colW, 4.3, w.t(fmt.Sprintf("Markt: Median %s/m² in %s (n = %d, Angebotspreise der letzten %d Tage); günstiger als %.0f %% der Vergleichsobjekte.",
			eur(s.Cmp.Median), s.Cmp.Scope, s.Cmp.N, window, 100-s.Cmp.Percentile)), "", "L", false)
	}

	// Score breakdown as compact chips.
	if parts := s.Result.Parts; len(parts) > 0 {
		pdf.Ln(1)
		pdf.SetX(x)
		w.chips(parts, x, colW)
	}
	if len(s.Result.Unverified) > 0 {
		pdf.SetX(x)
		w.font("I", 8, colWarn)
		pdf.MultiCell(colW, 4, w.t("Nicht angegeben (ungeprüft): "+strings.Join(s.Result.Unverified, ", ")), "", "L", false)
	}
	var tags []string
	if l.PriceDrop() > 0 {
		tags = append(tags, "Preis gesenkt um "+eur(l.PriceDrop()))
	}
	if len(s.Dups) > 0 {
		var srcs []string
		for _, d := range s.Dups {
			srcs = append(srcs, d.Source)
		}
		tags = append(tags, "auch auf "+strings.Join(srcs, ", "))
	}
	if l.Project {
		tags = append(tags, "Neubauprojekt")
	}
	if len(tags) > 0 {
		pdf.SetX(x)
		w.font("", 8, colGood)
		pdf.MultiCell(colW, 4, w.t(strings.Join(tags, " · ")), "", "L", false)
	}

	// Link.
	pdf.Ln(0.5)
	pdf.SetX(x)
	w.font("U", 8.5, colAccent)
	pdf.CellFormat(colW, 4.5, w.t("Inserat auf "+l.Source+" öffnen: "+truncate(l.URL, 95)), "", 1, "L", false, 0, l.URL)

	pdf.SetY(math.Max(pdf.GetY(), top+32) + 3)
	w.rule()
}

func (w *writer) marketBadge(s app.Scored, width float64) {
	pdf := w.pdf
	text, fg, bg := "kein Marktvergleich", colMuted, colNeutral
	if s.Cmp.OK {
		text = fmt.Sprintf("%+.0f %% vs. Markt", s.Cmp.DeviationPct)
		switch s.Cmp.Class() {
		case "below":
			fg, bg = colGood, colGoodBg
		case "above":
			fg, bg = colBad, colBadBg
		}
	}
	w.font("B", 8.5, fg)
	tw := pdf.GetStringWidth(w.t(text)) + 6
	w.fill(bg)
	x := pdf.GetX() + width - tw
	y := pdf.GetY()
	pdf.RoundedRect(x, y, tw, 5.5, 2.7, "1234", "F")
	pdf.SetXY(x, y)
	pdf.CellFormat(tw, 5.5, w.t(text), "", 0, "C", false, 0, "")
}

// chips renders the soft-score parts as "name ●●●○" style labels with a
// small bar, wrapping across lines.
func (w *writer) chips(parts []filter.Part, x, width float64) {
	pdf := w.pdf
	cx, cy := x, pdf.GetY()
	const h = 4.6
	for _, p := range parts {
		label := partLabel(p.Name)
		if p.Unknown {
			label += " ?"
		}
		w.font("", 7.5, colInk)
		lw := pdf.GetStringWidth(w.t(label))
		cw := lw + 4 + 9 + 2
		if cx+cw > x+width {
			cx, cy = x, cy+h+1
		}
		w.fill(colNeutral)
		pdf.RoundedRect(cx, cy, cw, h, 1.2, "1234", "F")
		pdf.SetXY(cx+1.5, cy)
		if p.Unknown {
			w.font("I", 7.5, colMuted)
		}
		pdf.CellFormat(lw+1, h, w.t(label), "", 0, "L", false, 0, "")
		bx := cx + lw + 3.5
		pdf.SetFillColor(255, 255, 255)
		pdf.Rect(bx, cy+1.7, 9, 1.3, "F")
		c := colAccent
		if p.Unknown {
			c = colMuted
		}
		w.fill(c)
		pdf.Rect(bx, cy+1.7, 9*math.Max(0, math.Min(1, p.Score)), 1.3, "F")
		cx += cw + 1.5
	}
	pdf.SetXY(x, cy+h+1.5)
}

func (w *writer) notes() {
	pdf := w.pdf
	if pdf.GetY() > pageH-margin-30 {
		pdf.AddPage()
	}
	w.font("", 7.5, colMuted)
	pdf.MultiCell(contentW, 3.8, w.t("Hinweise: Score 0-100 aus den weichen Kriterien des Profils; nicht angegebene Werte zählen neutral (0,5) und sind mit „?“ markiert. "+
		"Der Marktvergleich beruht auf Angebotspreisen (nicht Transaktionspreisen) der gescrapten Inserate; Neubauprojekte sind aus dem Median ausgenommen. "+
		"Merkmale wie Lift, Stockwerk, Provision oder Betriebskosten stammen teils aus dem Beschreibungstext und können ungenau sein. Alle Angaben ohne Gewähr - bitte im Originalinserat prüfen."), "", "L", false)
}

var deTransit = strings.NewReplacer("(per description)", "(laut Beschreibung)", "no U/S-Bahn within 1 km",
	"keine U-/S-Bahn im Umkreis von 1 km", "tram ", "Bim ", "tram", "Straßenbahn")

func factList(l *domain.Listing) [][2]string {
	var f [][2]string
	add := func(k, v string) {
		if v != "" {
			f = append(f, [2]string{k, v})
		}
	}
	add("Fläche", num(l.Area)+" m²")
	add("Zimmer", num(l.Rooms))
	add("Stockwerk", floor(l.Floor))
	add("Lift", tri(l.Elevator))
	out := tri(l.Outdoor)
	if len(l.OutdoorTypes) > 0 {
		out = strings.Join(l.OutdoorTypes, ", ")
		if l.OutdoorArea > 0 {
			out += " (" + num(l.OutdoorArea) + " m²)"
		}
	}
	add("Freifläche", out)
	add("Öffis", deTransit.Replace(transit.Brief(l.Lat, l.Lon, l.Text())))
	bt := l.BuildingType
	if l.YearBuilt != nil {
		bt = strings.TrimSpace(fmt.Sprintf("%s, Bj. %d", bt, *l.YearBuilt))
	}
	add("Bauart", orDash(bt))
	bk := "k. A."
	if l.OperatingCosts > 0 {
		bk = eur(l.OperatingCosts) + "/Monat"
		if l.Area > 0 {
			bk += " (" + strings.Replace(fmt.Sprintf("%.2f", l.OperatingCosts/l.Area), ".", ",", 1) + " €/m²)"
		}
	}
	add("Betriebskosten", bk)
	prov := map[domain.Tri]string{domain.Yes: "provisionsfrei", domain.No: "mit Provision"}[l.CommissionFree]
	add("Provision", orDash(prov))
	heating := l.Heating
	if l.Fuel != "" {
		heating = strings.TrimPrefix(heating+", "+l.Fuel, ", ")
	}
	add("Heizung", orDash(heating))
	add("Gefunden", l.FirstSeen.Local().Format("02.01.2006")+" · "+l.Source)
	return f
}

var partNames = map[string]string{
	"price": "Preis", "area": "Fläche", "rooms": "Zimmer", "floor": "Stockwerk", "year built": "Baujahr",
	"outdoor": "Freifläche", "elevator": "Lift", "parking": "Parkplatz", "commission-free": "provisionsfrei",
	"building type": "Bauart", "vs. market": "vs. Markt",
}

func partLabel(name string) string {
	if de, ok := partNames[name]; ok {
		return de
	}
	return name
}

func eur(v float64) string {
	if v <= 0 {
		return "-"
	}
	return "€ " + filter.FormatThousands(v)
}

func num(v float64) string {
	if v <= 0 {
		return "-"
	}
	if v == math.Trunc(v) {
		return fmt.Sprintf("%.0f", v)
	}
	s := strings.TrimSuffix(fmt.Sprintf("%.1f", v), ".0")
	return strings.Replace(s, ".", ",", 1)
}

func floor(f *int) string {
	switch {
	case f == nil:
		return "k. A."
	case *f == 0:
		return "Erdgeschoss"
	case *f < 0:
		return "Untergeschoss"
	}
	return fmt.Sprintf("%d. Stock", *f)
}

func tri(t domain.Tri) string {
	return map[domain.Tri]string{domain.Yes: "ja", domain.No: "nein", domain.Unknown: "k. A."}[t]
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

func hardSummary(h *filter.Hard) string {
	var p []string
	if len(h.Districts) > 0 {
		var ds []string
		for _, d := range h.Districts {
			ds = append(ds, fmt.Sprint(d))
		}
		p = append(p, "Bezirke "+strings.Join(ds, ", "))
	} else {
		p = append(p, "alle Bezirke")
	}
	rng := func(name string, lo, hi float64, unit string) {
		switch {
		case lo > 0 && hi > 0:
			p = append(p, fmt.Sprintf("%s %s–%s%s", name, fmtVal(lo, unit), fmtVal(hi, unit), unitSuffix(unit)))
		case lo > 0:
			p = append(p, fmt.Sprintf("%s ab %s%s", name, fmtVal(lo, unit), unitSuffix(unit)))
		case hi > 0:
			p = append(p, fmt.Sprintf("%s bis %s%s", name, fmtVal(hi, unit), unitSuffix(unit)))
		}
	}
	rng("Preis", h.PriceMin, h.PriceMax, "€")
	rng("Fläche", h.AreaMin, h.AreaMax, "m²")
	rng("Zimmer", h.RoomsMin, h.RoomsMax, "")
	rng("€/m²", 0, h.PricePerM2Max, "€")
	if h.FloorMin != nil {
		p = append(p, fmt.Sprintf("ab %d. Stock", *h.FloorMin))
	}
	if len(h.BuildingTypes) > 0 {
		p = append(p, strings.Join(h.BuildingTypes, "/"))
	}
	flags := map[string]bool{"mit Freifläche": h.RequireOutdoor, "mit Lift": h.RequireElevator,
		"kein Baurecht": h.ExcludeLeasehold, "nicht vermietet": h.ExcludeRented, "keine Neubauprojekte": h.ExcludeProjects,
		"keine Gasheizung": h.ExcludeGasHeating}
	for _, k := range []string{"mit Freifläche", "mit Lift", "kein Baurecht", "nicht vermietet", "keine Neubauprojekte", "keine Gasheizung"} {
		if flags[k] {
			p = append(p, k)
		}
	}
	if len(h.ExcludeKeywords) > 0 {
		p = append(p, "ohne „"+strings.Join(h.ExcludeKeywords, "“, „")+"“")
	}
	return strings.Join(p, " · ")
}

func fmtVal(v float64, unit string) string {
	if unit == "€" {
		return "€ " + filter.FormatThousands(v)
	}
	return num(v)
}

func unitSuffix(unit string) string {
	if unit == "m²" {
		return " m²"
	}
	return ""
}

func softSummary(s *filter.Soft) string {
	type kv struct {
		name string
		w    float64
	}
	items := []kv{
		{"Preis", s.Price.Weight}, {"Fläche", s.Area.Weight}, {"Zimmer", s.Rooms.Weight}, {"Stockwerk", s.Floor.Weight},
		{"€/m²", s.PricePerM2.Weight}, {"Betriebskosten", s.OperatingCostsPerM2.Weight}, {"Baujahr", s.YearBuilt.Weight},
		{"Freifläche", s.Outdoor.Weight}, {"Lift", s.Elevator.Weight}, {"Parkplatz", s.Parking.Weight},
		{"provisionsfrei", s.CommissionFree.Weight}, {"Bauart", s.BuildingType.Weight}, {"unter Marktpreis", s.BelowMarket.Weight},
		{"Öffi-Nähe", s.Transit.Weight},
	}
	for _, k := range s.Keywords {
		name := k.Label
		if name == "" {
			name = strings.Join(k.Words, "/")
		}
		items = append(items, kv{name, k.Weight})
	}
	var p []string
	for _, it := range items {
		if it.w > 0 {
			p = append(p, fmt.Sprintf("%s ×%s", it.name, num(it.w)))
		}
	}
	return strings.Join(p, ", ")
}
