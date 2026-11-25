// Package web serves the local web UI.
package web

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"apartments/internal/app"
	"apartments/internal/config"
	"apartments/internal/domain"
	"apartments/internal/filter"
	"apartments/internal/market"
	"apartments/internal/store"
	"apartments/internal/transit"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

// Server is the HTTP handler.
type Server struct {
	app   *app.App
	log   *slog.Logger
	pages map[string]*template.Template
	mux   *http.ServeMux
}

// New creates the web server.
func New(a *app.App, log *slog.Logger) (*Server, error) {
	s := &Server{app: a, log: log, pages: map[string]*template.Template{}}
	for _, p := range []string{"index", "listing", "profiles", "market", "admin", "settings"} {
		t, err := template.New("").Funcs(funcs).ParseFS(templateFS,
			"templates/layout.html", "templates/partials.html", "templates/"+p+".html")
		if err != nil {
			return nil, fmt.Errorf("template %s: %w", p, err)
		}
		s.pages[p] = t
	}
	static, _ := fs.Sub(staticFS, "static")
	m := http.NewServeMux()
	m.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	m.HandleFunc("GET /{$}", s.index)
	m.HandleFunc("POST /seen", s.markSeen)
	m.HandleFunc("GET /listing/{id}", s.listing)
	m.HandleFunc("GET /profiles", s.profiles)
	m.HandleFunc("POST /profiles", s.saveProfile)
	m.HandleFunc("POST /profiles/preview", s.previewProfile)
	m.HandleFunc("POST /profiles/delete", s.deleteProfile)
	m.HandleFunc("GET /market", s.market)
	m.HandleFunc("GET /admin", s.admin)
	m.HandleFunc("GET /admin/status", s.adminStatus)
	m.HandleFunc("GET /status/pill", s.statusPill)
	m.HandleFunc("POST /scrape", s.scrapeNow)
	m.HandleFunc("POST /scrape/cancel", s.cancelScrape)
	m.HandleFunc("GET /settings", s.settings)
	m.HandleFunc("POST /settings", s.saveSettings)
	s.mux = m
	return s, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	s.mux.ServeHTTP(w, r)
}

// page is the data common to every page.
type page struct {
	Title    string
	Nav      string
	Profile  string
	Profiles []string
	Status   app.Status
	Data     any
}

func (s *Server) currentProfile(w http.ResponseWriter, r *http.Request) string {
	names := s.app.ProfileNames()
	valid := func(n string) bool {
		for _, x := range names {
			if x == n {
				return true
			}
		}
		return false
	}
	if p := r.URL.Query().Get("p"); valid(p) {
		http.SetCookie(w, &http.Cookie{Name: "profile", Value: url.QueryEscape(p), Path: "/", MaxAge: 365 * 86400, SameSite: http.SameSiteLaxMode, HttpOnly: true})
		return p
	}
	if c, err := r.Cookie("profile"); err == nil {
		if p, _ := url.QueryUnescape(c.Value); valid(p) {
			return p
		}
	}
	return names[0]
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, name, tmpl string, p page) {
	p.Profiles = s.app.ProfileNames()
	p.Status = s.app.Status()
	if p.Profile == "" {
		p.Profile = s.currentProfile(w, r)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.pages[name].ExecuteTemplate(w, tmpl, p); err != nil {
		s.log.Error("render", "page", name, "err", err)
	}
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	s.log.Error("request failed", "err", err)
	http.Error(w, err.Error(), http.StatusInternalServerError)
}

// --- results ---

type indexData struct {
	Query     app.Query
	Results   []app.Scored
	Passing   int
	NewCount  int
	Profile   *filter.Profile
	Sources   []sourceOpt
	LastVisit time.Time
	Total     int
}

type sourceOpt struct{ Name, Label string }

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	prof := s.currentProfile(w, r)
	query := app.Query{
		Profile:     prof,
		IncludeFail: q.Get("all") == "1",
		Sort:        q.Get("sort"),
		OnlyNew:     q.Get("new") == "1",
		Source:      q.Get("source"),
	}
	res, err := s.app.Results(r.Context(), query)
	if err != nil {
		s.fail(w, err)
		return
	}
	p, _, _ := s.app.Profile(prof)
	d := indexData{Query: query, Results: res, Profile: p, LastVisit: s.app.LastVisit(r.Context()), Total: len(res)}
	for _, x := range res {
		if x.Result.Pass {
			d.Passing++
		}
		if x.New {
			d.NewCount++
		}
	}
	const maxRows = 300
	if len(d.Results) > maxRows {
		d.Results = d.Results[:maxRows]
	}
	for _, src := range s.app.Sources() {
		d.Sources = append(d.Sources, sourceOpt{src.Name(), src.Label()})
	}
	tmpl := "layout"
	if r.Header.Get("HX-Request") == "true" && r.Header.Get("HX-Target") == "results" {
		tmpl = "results"
	}
	s.render(w, r, "index", tmpl, page{Title: "Results", Nav: "results", Profile: prof, Data: d})
}

func (s *Server) markSeen(w http.ResponseWriter, r *http.Request) {
	if err := s.app.MarkSeen(r.Context()); err != nil {
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// --- listing detail ---

type listingData struct {
	S       *app.Scored
	History []store.PricePoint
	Hist    *histogram
	Window  int
	Transit []transit.Near // nearest stop per line (when coordinates are known)
}

func (s *Server) listing(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	prof := s.currentProfile(w, r)
	sc, hist, err := s.app.Listing(r.Context(), id, prof)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	d := listingData{S: sc, History: hist, Hist: buildHistogram(s.app.Market().Histogram(sc.L), sc.L.PricePerM2(), sc.Cmp.Median),
		Window: s.app.Config().Market.WindowDays}
	if sc.L.HasLocation() {
		d.Transit = transit.Nearest(sc.L.Lat, sc.L.Lon, 1000)
		if len(d.Transit) > 8 {
			d.Transit = d.Transit[:8]
		}
	}
	s.render(w, r, "listing", "layout", page{Title: sc.L.Title, Nav: "results", Profile: prof, Data: d})
}

// histogram is a pre-computed SVG bar chart of €/m² in the listing's segment.
type histogram struct {
	Bars        []bar
	W, H        int
	MedianX     float64
	MinLabel    string
	MaxLabel    string
	MedianLabel string
	N           int
}

type bar struct {
	X, Y, W, H float64
	Me         bool
	Label      string
}

func buildHistogram(vals []float64, me, median float64) *histogram {
	if len(vals) < 5 || me <= 0 {
		return nil
	}
	const bins, w, h, pad = 24, 340, 110, 14
	lo, hi := vals[int(float64(len(vals))*0.02)], vals[int(float64(len(vals)-1)*0.98)]
	lo, hi = math.Min(lo, me), math.Max(hi, me)
	if hi <= lo {
		return nil
	}
	step := (hi - lo) / bins
	counts := make([]int, bins)
	for _, v := range vals {
		if v < lo || v > hi {
			continue
		}
		i := min(int((v-lo)/step), bins-1)
		counts[i]++
	}
	maxC := 1
	for _, c := range counts {
		maxC = max(maxC, c)
	}
	meBin := min(int((me-lo)/step), bins-1)
	bw := float64(w) / bins
	hg := &histogram{W: w, H: h + pad, N: len(vals),
		MinLabel: "€ " + filter.FormatThousands(lo), MaxLabel: "€ " + filter.FormatThousands(hi),
		MedianLabel: "median € " + filter.FormatThousands(median)}
	for i, c := range counts {
		bh := float64(c) / float64(maxC) * (h - 4)
		hg.Bars = append(hg.Bars, bar{X: float64(i)*bw + 1, Y: h - bh, W: bw - 2, H: bh, Me: i == meBin,
			Label: fmt.Sprintf("€ %s–%s: %d", filter.FormatThousands(lo+float64(i)*step), filter.FormatThousands(lo+float64(i+1)*step), c)})
	}
	hg.MedianX = (median - lo) / (hi - lo) * w
	return hg
}

// --- profiles ---

type profilesData struct {
	Name    string
	YAML    string
	Error   string
	Saved   bool
	Matches int
}

func (s *Server) profiles(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	if name == "" {
		name = s.currentProfile(w, r)
	}
	_, y, ok := s.app.Profile(name)
	if !ok {
		y = defaultProfileYAML
	}
	d := profilesData{Name: name, YAML: y, Saved: r.URL.Query().Get("saved") == "1"}
	if ok {
		d.Matches = s.countMatches(r.Context(), name)
	}
	s.render(w, r, "profiles", "layout", page{Title: "Profiles", Nav: "profiles", Data: d})
}

var reProfileName = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,40}$`)

func (s *Server) saveProfile(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.FormValue("name"))
	y := r.FormValue("yaml")
	d := profilesData{Name: name, YAML: y}
	if !reProfileName.MatchString(name) {
		d.Error = "Profile name may only contain letters, digits, '-' and '_' (max 40)."
	} else if _, err := s.app.SaveProfile(r.Context(), name, y); err != nil {
		d.Error = err.Error()
	}
	if d.Error != "" {
		w.WriteHeader(http.StatusUnprocessableEntity)
		s.render(w, r, "profiles", "layout", page{Title: "Profiles", Nav: "profiles", Data: d})
		return
	}
	http.Redirect(w, r, "/profiles?saved=1&name="+url.QueryEscape(name)+"&p="+url.QueryEscape(name), http.StatusSeeOther)
}

func (s *Server) previewProfile(w http.ResponseWriter, r *http.Request) {
	d := profilesData{Name: r.FormValue("name")}
	p, err := app.ParseProfile(d.Name, r.FormValue("yaml"))
	if err != nil {
		d.Error = err.Error()
	} else {
		d.Matches = s.countWith(r.Context(), p)
	}
	s.render(w, r, "profiles", "preview", page{Data: d})
}

func (s *Server) deleteProfile(w http.ResponseWriter, r *http.Request) {
	if err := s.app.DeleteProfile(r.Context(), r.FormValue("name")); err != nil {
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, "/profiles", http.StatusSeeOther)
}

func (s *Server) countMatches(ctx context.Context, name string) int {
	res, err := s.app.Results(ctx, app.Query{Profile: name})
	if err != nil {
		return 0
	}
	return len(res)
}

func (s *Server) countWith(ctx context.Context, p *filter.Profile) int {
	ls, err := s.app.Store().All(ctx, true)
	if err != nil {
		return 0
	}
	ix := s.app.Market()
	seen := map[int64]bool{}
	n := 0
	for _, l := range ls {
		if l.GroupID != 0 {
			if seen[l.GroupID] {
				continue
			}
			seen[l.GroupID] = true
		}
		if p.Evaluate(l, ix.Compare(l).Dev()).Pass {
			n++
		}
	}
	return n
}

// --- market ---

type marketData struct {
	Districts []districtRow
	CityMed   float64
	CityN     int
	Buckets   []string
	Window    int
	MinSample int
	HasRef    bool
}

type districtRow struct {
	market.DistrictStat
	Trend    string // SVG polyline points
	TrendPct float64
	HasTrend bool
}

func (s *Server) market(w http.ResponseWriter, r *http.Request) {
	ix := s.app.Market()
	snaps, err := s.app.Store().Snapshots(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	series := map[int][]float64{}
	for _, sn := range snaps {
		series[sn.District] = append(series[sn.District], sn.Median)
	}
	d := marketData{Buckets: []string{"<50 m²", "50–80 m²", "≥80 m²"},
		Window: s.app.Config().Market.WindowDays, MinSample: s.app.Config().Market.MinSample}
	d.CityMed, d.CityN = ix.City()
	for _, st := range ix.Districts() {
		row := districtRow{DistrictStat: st}
		if st.Ref > 0 {
			d.HasRef = true
		}
		if v := series[st.District.Postcode]; len(v) >= 2 {
			row.HasTrend = true
			row.Trend = sparkline(v, 80, 20)
			row.TrendPct = (v[len(v)-1] - v[0]) / v[0] * 100
		}
		d.Districts = append(d.Districts, row)
	}
	s.render(w, r, "market", "layout", page{Title: "Market", Nav: "market", Data: d})
}

func sparkline(v []float64, w, h float64) string {
	lo, hi := v[0], v[0]
	for _, x := range v {
		lo, hi = math.Min(lo, x), math.Max(hi, x)
	}
	if hi == lo {
		hi = lo + 1
	}
	var b strings.Builder
	for i, x := range v {
		px := float64(i) / float64(len(v)-1) * w
		py := h - 1 - (x-lo)/(hi-lo)*(h-2)
		fmt.Fprintf(&b, "%.1f,%.1f ", px, py)
	}
	return b.String()
}

// --- admin (scraper runs) ---

type adminData struct {
	Runs     []store.Run
	Sources  []sourceOpt
	Config   *config.Config
	Interval string
}

func (s *Server) admin(w http.ResponseWriter, r *http.Request) {
	runs, err := s.app.Store().RecentRuns(r.Context(), 30)
	if err != nil {
		s.fail(w, err)
		return
	}
	cfg := s.app.Config()
	d := adminData{Runs: runs, Config: cfg, Interval: cfg.Scrape.Interval.String()}
	for _, src := range s.app.Sources() {
		d.Sources = append(d.Sources, sourceOpt{src.Name(), src.Label()})
	}
	s.render(w, r, "admin", "layout", page{Title: "Search runs", Nav: "admin", Data: d})
}

// adminStatus renders the run card. While a run is polled (poll=1) and has
// just finished, the whole page reloads to show the new run in the table.
func (s *Server) adminStatus(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("poll") == "1" && !s.app.Status().Running {
		w.Header().Set("HX-Refresh", "true")
	}
	s.renderStatus(w, r)
}

func (s *Server) renderStatus(w http.ResponseWriter, r *http.Request) {
	d := adminData{Config: s.app.Config()}
	for _, src := range s.app.Sources() {
		d.Sources = append(d.Sources, sourceOpt{src.Name(), src.Label()})
	}
	s.render(w, r, "admin", "status", page{Data: d})
}

func (s *Server) statusPill(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, "admin", "statuspill", page{})
}

func (s *Server) scrapeNow(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	if err := s.app.StartScrape(scrapeOptions(r, s.app)); err != nil && !errors.Is(err, app.ErrBusy) {
		s.fail(w, err)
		return
	}
	if r.Header.Get("HX-Request") == "true" {
		s.renderStatus(w, r)
		return
	}
	http.Redirect(w, r, "/admin", http.StatusSeeOther)
}

func (s *Server) cancelScrape(w http.ResponseWriter, r *http.Request) {
	s.app.Cancel()
	if r.Header.Get("HX-Request") == "true" {
		s.renderStatus(w, r)
		return
	}
	http.Redirect(w, r, "/admin", http.StatusSeeOther)
}

// --- template helpers ---

var funcs = template.FuncMap{
	"eur": func(v float64) string {
		if v <= 0 {
			return "–"
		}
		return "€ " + filter.FormatThousands(v)
	},
	"num": func(v float64) string {
		if v <= 0 {
			return "–"
		}
		if v == math.Trunc(v) {
			return strconv.FormatFloat(v, 'f', 0, 64)
		}
		return strings.Replace(strconv.FormatFloat(v, 'f', 1, 64), ".", ",", 1)
	},
	"pct":      func(v float64) string { return fmt.Sprintf("%+.0f %%", v) },
	"pct0":     func(v float64) string { return fmt.Sprintf("%.0f", v) },
	"sub100":   func(v float64) float64 { return 100 - v },
	"district": domain.DistrictLabel,
	"ago":      ago,
	"date":     func(t time.Time) string { return t.Local().Format("02.01.2006 15:04") },
	"day":      func(t time.Time) string { return t.Local().Format("02.01.2006") },
	"isZero":   func(t time.Time) bool { return t.IsZero() || t.Unix() <= 0 },
	"floor": func(f *int) string {
		switch {
		case f == nil:
			return "–"
		case *f == 0:
			return "EG"
		case *f < 0:
			return "UG"
		default:
			return strconv.Itoa(*f) + ". OG"
		}
	},
	"tri":     func(t domain.Tri) string { return map[domain.Tri]string{domain.Yes: "yes", domain.No: "no"}[t] },
	"width":   func(score float64) string { return fmt.Sprintf("%.0f%%", math.Max(0, math.Min(100, score))) },
	"width01": func(score float64) string { return fmt.Sprintf("%.0f%%", math.Max(0, math.Min(1, score))*100) },
	"joinStr": strings.Join,
	"perM2": func(cost, area float64) string {
		if cost <= 0 || area <= 0 {
			return ""
		}
		return fmt.Sprintf("€ %.2f/m²", cost/area)
	},
	"add": func(a, b int) int { return a + b },
	"eta": func(d time.Duration) string {
		switch {
		case d < 10*time.Second:
			return "a few seconds"
		case d < time.Minute:
			return fmt.Sprintf("about %d s", int(d.Seconds()/5)*5)
		case d < time.Hour:
			return fmt.Sprintf("about %d min", int(math.Ceil(d.Minutes())))
		default:
			return fmt.Sprintf("about %d h %d min", int(d.Hours()), int(d.Minutes())%60)
		}
	},
	"until": func(t time.Time) string {
		d := time.Until(t)
		switch {
		case d < time.Minute:
			return "in less than a minute"
		case d < time.Hour:
			return fmt.Sprintf("in %d min", int(math.Ceil(d.Minutes())))
		default:
			return fmt.Sprintf("in %.1f h", d.Hours())
		}
	},
	"meters":       transit.FormatDistance,
	"transitBrief": func(l *domain.Listing) string { return transit.Brief(l.Lat, l.Lon, l.Text()) },
	"kindLabel":    func(k transit.Kind) string { return transit.KindLabel(k) },
	"fnum": func(v float64) string {
		if v == 0 {
			return ""
		}
		return strconv.FormatFloat(v, 'f', -1, 64)
	},
	"fnum0": func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) },
	"optint": func(p *int) string {
		if p == nil {
			return ""
		}
		return strconv.Itoa(*p)
	},
	"hasInt":   func(xs []int, x int) bool { return slices.Contains(xs, x) },
	"hasStr":   func(xs []string, x string) bool { return slices.Contains(xs, x) },
	"pctf":     func(f float64) string { return fmt.Sprintf("%.0f", f) },
	"pctw":     func(f float64) string { return fmt.Sprintf("%.1f%%", math.Max(0, math.Min(100, f))) },
	"stepw":    func(f float64) string { return fmt.Sprintf("%.0f%%", math.Max(0, math.Min(1, f))*100) },
	"duration": func(a, b time.Time) string { return b.Sub(a).Round(time.Second).String() },
	"deref":    func(i *int) int { return *i },
	"sel": func(a, b string) template.HTMLAttr {
		return template.HTMLAttr(map[bool]string{true: "selected", false: ""}[a == b])
	},
	"checked": func(b bool) template.HTMLAttr {
		return template.HTMLAttr(map[bool]string{true: "checked", false: ""}[b])
	},
	"safeURL": func(s string) template.URL {
		if strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://") {
			return template.URL(s)
		}
		return ""
	},
}

func ago(t time.Time) string {
	if t.IsZero() || t.Unix() <= 0 {
		return "never"
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%d days ago", int(d.Hours()/24))
	}
}

const defaultProfileYAML = `# New profile — see the help panel for all options.
hard:
  districts: [1030, 1040, 1050]
  price_max: 450000
  area_min: 55
soft:
  price: { max: 400000, tolerance_pct: 10, weight: 3 }
  outdoor: { weight: 2 }
  below_market: { weight: 3 }
`
