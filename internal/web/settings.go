package web

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"apartments/internal/app"
	"apartments/internal/config"
	"apartments/internal/domain"
	"apartments/internal/filter"
	"apartments/internal/source"
)

// --- settings page: all configuration as a form ---

type settingsData struct {
	Cfg         *config.Config
	Name        string // profile being edited
	P           *filter.Profile
	Districts   []domain.District
	Sources     []sourceToggle
	Ranges      []rangeRow
	Prefs       []prefRow
	Lines       []lineRow
	Keywords    []filter.KeywordPref
	ConfigPath  string
	Saved       bool
	Errors      []string
	Restart     []string
	Matches     int
	MatchesOK   bool
	DefaultFull float64
	DefaultMax  float64
}

type sourceToggle struct {
	Name, Label string
	Enabled     bool
}

type rangeRow struct {
	Key, Label, Unit, Help string
	R                      filter.Range
}

type prefRow struct {
	Key, Label string
	P          filter.Pref
}

type lineRow struct {
	Key, Label string
	Value      float64
}

// transitLineKeys are the line values the form offers ("U" = other U-Bahn lines).
var transitLineKeys = []struct{ Key, Label string }{
	{"U6", "U6"}, {"U4", "U4"}, {"U3", "U3"}, {"U", "other U-Bahn (U1, U2)"}, {"S", "S-Bahn"}, {"tram", "Tram"},
}

func (s *Server) settingsData(cfg *config.Config, name string) settingsData {
	p := cfg.Profiles[name]
	if p == nil {
		p = &filter.Profile{Name: name}
	}
	d := settingsData{Cfg: cfg, Name: name, P: p, Districts: domain.Districts, ConfigPath: s.app.ConfigPath(),
		Keywords:    append(slices.Clone(p.Soft.Keywords), filter.KeywordPref{}, filter.KeywordPref{}),
		DefaultFull: filter.DefaultTransitFullWithin, DefaultMax: filter.DefaultTransitMaxDistance}
	for _, n := range source.Names() {
		label := n
		for _, src := range s.app.Sources() {
			if src.Name() == n {
				label = src.Label()
			}
		}
		sc, ok := cfg.Scrape.Sources[n]
		d.Sources = append(d.Sources, sourceToggle{Name: n, Label: label, Enabled: !ok || sc.Enabled})
	}
	so := &p.Soft
	d.Ranges = []rangeRow{
		{"price", "Price", "€", "", so.Price},
		{"area", "Living area", "m²", "", so.Area},
		{"rooms", "Rooms", "", "", so.Rooms},
		{"floor", "Floor", "", "0 = ground floor", so.Floor},
		{"price_per_m2", "Price per m²", "€", "", so.PricePerM2},
		{"operating_costs_per_m2", "Betriebskosten per m²", "€/month", "", so.OperatingCostsPerM2},
		{"year_built", "Year built", "", "", so.YearBuilt},
	}
	d.Prefs = []prefRow{
		{"outdoor", "Outdoor space (balcony, terrace, garden)", so.Outdoor},
		{"parking", "Parking", so.Parking},
		{"commission_free", "Commission-free", so.CommissionFree},
	}
	for _, k := range transitLineKeys {
		line, mode := k.Key, k.Key
		if k.Key == "U" || k.Key == "S" || k.Key == "tram" {
			line = ""
		} else {
			mode = "U"
		}
		d.Lines = append(d.Lines, lineRow{Key: k.Key, Label: k.Label, Value: so.Transit.LineValue(line, mode)})
	}
	return d
}

func (s *Server) settings(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("profile")
	if name == "" {
		name = s.currentProfile(w, r)
	}
	cfg := s.app.EditableConfig()
	d := s.settingsData(cfg, name)
	d.Saved = r.URL.Query().Get("saved") == "1"
	d.Restart = s.app.RestartNeeded()
	if _, ok := cfg.Profiles[name]; ok {
		d.Matches, d.MatchesOK = s.countMatches(r.Context(), name), true
	}
	s.render(w, r, "settings", "layout", page{Title: "Settings", Nav: "settings", Data: d})
}

func (s *Server) saveSettings(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	name := strings.TrimSpace(r.FormValue("profile"))
	if name == "" {
		name = "default"
	}
	cfg := s.app.EditableConfig()
	f := &form{r: r}
	if !reProfileName.MatchString(name) {
		f.errs = append(f.errs, "Profile name may only contain letters, digits, '-' and '_' (max 40).")
	}
	applySettingsForm(f, cfg, name)
	var err error
	if len(f.errs) == 0 {
		if err = cfg.Validate(); err == nil {
			_, err = s.app.UpdateConfig(r.Context(), cfg)
		}
		if err != nil {
			f.errs = append(f.errs, strings.Split(err.Error(), "\n")...)
		}
	}
	if len(f.errs) > 0 {
		d := s.settingsData(cfg, name)
		d.Errors = f.errs
		w.WriteHeader(http.StatusUnprocessableEntity)
		s.render(w, r, "settings", "layout", page{Title: "Settings", Nav: "settings", Data: d})
		return
	}
	http.Redirect(w, r, "/settings?saved=1&profile="+url.QueryEscape(name)+"&p="+url.QueryEscape(name), http.StatusSeeOther)
}

// applySettingsForm copies the form values into cfg (and its profile name).
func applySettingsForm(f *form, cfg *config.Config, name string) {
	// Server (restart required).
	cfg.DB = f.str("db")
	cfg.Listen = f.str("listen")
	cfg.CacheDir = f.str("cache_dir")
	cfg.ReferencePrices = f.str("reference_prices")

	sc := &cfg.Scrape
	sc.Interval = f.dur("scrape.interval")
	sc.RunOnStart = f.bool("scrape.run_on_start")
	sc.MinDelay = f.dur("scrape.min_delay")
	sc.CacheTTL = f.dur("scrape.cache_ttl")
	sc.MaxPages = f.int("scrape.max_pages")
	sc.DetailMaxPerRun = f.int("scrape.detail_max_per_run")
	sc.DetailMaxAge = f.dur("scrape.detail_max_age")
	sc.Geocode = f.bool("scrape.geocode")
	if ua := f.str("scrape.user_agent"); ua != "" {
		sc.UserAgent = ua
	}
	sc.Districts = f.ints("scrape.districts")
	sc.Sources = map[string]config.SourceConfig{}
	for _, n := range source.Names() {
		sc.Sources[n] = config.SourceConfig{Enabled: f.bool("source." + n)}
	}

	cfg.Market.WindowDays = f.int("market.window_days")
	cfg.Market.MinSample = f.int("market.min_sample")
	cfg.Market.ThresholdPct = f.float("market.threshold_pct")

	p := &filter.Profile{Name: name}
	if old := cfg.Profiles[name]; old != nil {
		cp := *old
		p = &cp
	}
	h := &p.Hard
	h.Districts = f.ints("hard.districts")
	h.PriceMin, h.PriceMax = f.float("hard.price_min"), f.float("hard.price_max")
	h.AreaMin, h.AreaMax = f.float("hard.area_min"), f.float("hard.area_max")
	h.RoomsMin, h.RoomsMax = f.float("hard.rooms_min"), f.float("hard.rooms_max")
	h.PricePerM2Max = f.float("hard.price_per_m2_max")
	h.FloorMin = f.optInt("hard.floor_min")
	h.BuildingTypes = f.r.Form["hard.building_types"]
	h.RequireOutdoor = f.bool("hard.require_outdoor")
	h.RequireElevator = f.bool("hard.require_elevator")
	h.ExcludeRented = f.bool("hard.exclude_rented")
	h.ExcludeLeasehold = f.bool("hard.exclude_leasehold")
	h.ExcludeProjects = f.bool("hard.exclude_projects")
	h.ExcludeGasHeating = f.bool("hard.exclude_gas_heating")
	h.ExcludeKeywords = f.list("hard.exclude_keywords")
	h.StrictUnknown = f.bool("hard.strict_unknown")

	so := &p.Soft
	so.Price = f.rng("soft.price")
	so.Area = f.rng("soft.area")
	so.Rooms = f.rng("soft.rooms")
	so.Floor = f.rng("soft.floor")
	so.PricePerM2 = f.rng("soft.price_per_m2")
	so.OperatingCostsPerM2 = f.rng("soft.operating_costs_per_m2")
	so.YearBuilt = f.rng("soft.year_built")
	so.Outdoor = f.pref("soft.outdoor")
	so.Parking = f.pref("soft.parking")
	so.CommissionFree = f.pref("soft.commission_free")
	so.Elevator = filter.ElevatorPref{Pref: f.pref("soft.elevator"), NotNeededUpToFloor: f.optInt("soft.elevator.not_needed_up_to_floor")}
	so.BuildingType = filter.BuildingTypePref{Prefer: f.str("soft.building_type.prefer"), Weight: f.float("soft.building_type.weight")}
	so.BelowMarket = filter.MarketPref{Weight: f.float("soft.below_market.weight"),
		Best: f.float("soft.below_market.best"), Worst: f.float("soft.below_market.worst")}

	// Transit: keep line entries the form doesn't show (e.g. "49: 0.9"),
	// store the shown ones only where they differ from the defaults.
	t := filter.TransitPref{Weight: f.float("soft.transit.weight"),
		FullWithin: f.float("soft.transit.full_within"), MaxDistance: f.float("soft.transit.max_distance")}
	lines := maps.Clone(so.Transit.Lines)
	if lines == nil {
		lines = map[string]float64{}
	}
	for _, k := range transitLineKeys {
		delete(lines, k.Key)
		v := f.float("soft.transit.lines." + k.Key)
		if def, ok := filter.DefaultTransitLines[k.Key]; !ok || def != v {
			lines[k.Key] = v
		}
	}
	if len(lines) > 0 {
		t.Lines = lines
	}
	if t.FullWithin == filter.DefaultTransitFullWithin {
		t.FullWithin = 0
	}
	if t.MaxDistance == filter.DefaultTransitMaxDistance {
		t.MaxDistance = 0
	}
	so.Transit = t

	so.Keywords = nil
	for i := 0; ; i++ {
		prefix := "soft.keywords." + strconv.Itoa(i)
		if _, ok := f.r.Form[prefix+".words"]; !ok {
			break
		}
		words := f.list(prefix + ".words")
		if len(words) == 0 {
			continue
		}
		so.Keywords = append(so.Keywords, filter.KeywordPref{Label: f.str(prefix + ".label"), Words: words,
			Weight: f.float(prefix + ".weight"), Avoid: f.bool(prefix + ".avoid")})
	}
	cfg.Profiles[name] = p
}

// form reads typed values from a parsed request form, collecting errors.
type form struct {
	r    *http.Request
	errs []string
}

func (f *form) str(name string) string { return strings.TrimSpace(f.r.FormValue(name)) }

func (f *form) bool(name string) bool { return f.r.FormValue(name) != "" }

func (f *form) float(name string) float64 {
	v := strings.ReplaceAll(f.str(name), ",", ".")
	if v == "" {
		return 0
	}
	x, err := strconv.ParseFloat(v, 64)
	if err != nil {
		f.errs = append(f.errs, fmt.Sprintf("%s: %q is not a number", name, v))
	}
	return x
}

func (f *form) int(name string) int {
	v := f.str(name)
	if v == "" {
		return 0
	}
	x, err := strconv.Atoi(v)
	if err != nil {
		f.errs = append(f.errs, fmt.Sprintf("%s: %q is not a whole number", name, v))
	}
	return x
}

// optInt returns nil for an empty field.
func (f *form) optInt(name string) *int {
	if f.str(name) == "" {
		return nil
	}
	x := f.int(name)
	return &x
}

func (f *form) dur(name string) config.Duration {
	d, err := config.ParseDuration(f.str(name))
	if err != nil {
		f.errs = append(f.errs, name+": "+err.Error())
	}
	return d
}

// ints reads repeated values (checkbox groups).
func (f *form) ints(name string) []int {
	var out []int
	for _, v := range f.r.Form[name] {
		if x, err := strconv.Atoi(v); err == nil {
			out = append(out, x)
		}
	}
	return out
}

// list splits a comma-separated field.
func (f *form) list(name string) []string {
	var out []string
	for p := range strings.SplitSeq(f.str(name), ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func (f *form) rng(prefix string) filter.Range {
	return filter.Range{Min: f.float(prefix + ".min"), Max: f.float(prefix + ".max"),
		Tolerance: f.float(prefix + ".tolerance"), TolerancePct: f.float(prefix + ".tolerance_pct"),
		Weight: f.float(prefix + ".weight")}
}

func (f *form) pref(prefix string) filter.Pref {
	return filter.Pref{Weight: f.float(prefix + ".weight"), Avoid: f.bool(prefix + ".avoid")}
}

// --- run control ---

// scrapeOptions reads the run form of the Scraper page.
func scrapeOptions(r *http.Request, a *app.App) app.ScrapeOptions {
	opts := app.ScrapeOptions{NoDetail: r.FormValue("no_detail") != "", NoGeocode: r.FormValue("no_geocode") != ""}
	if n, err := strconv.Atoi(r.FormValue("max_pages")); err == nil && n > 0 {
		opts.MaxPages = n
	}
	if r.FormValue("pick_sources") != "" {
		opts.Sources = r.Form["source"]
		if len(opts.Sources) == 0 {
			opts.Sources = []string{"-"} // none selected: run nothing but geocoding/market
		}
	}
	return opts
}
