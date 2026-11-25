package web

import (
	"context"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"apartments/internal/app"
	"apartments/internal/config"
	"apartments/internal/domain"
	"apartments/internal/filter"
	"apartments/internal/store"
)

func TestPagesRender(t *testing.T) {
	ctx := context.Background()
	cfg := config.Default()
	cfg.DB = filepath.Join(t.TempDir(), "w.db")
	cfg.CacheDir, cfg.ReferencePrices = "", ""
	cfg.Market.MinSample = 1
	cfg.Profiles = map[string]*filter.Profile{"default": {Soft: filter.Soft{Outdoor: filter.Pref{Weight: 1}, BelowMarket: filter.MarketPref{Weight: 1}}}}
	st, err := store.Open(cfg.DB)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	floor := 2
	for i, p := range []float64{300000, 350000, 420000, 380000, 500000, 310000} {
		l := &domain.Listing{Source: "willhaben", ExternalID: string(rune('a' + i)), Title: "Altbau <script>x</script>", URL: "https://www.willhaben.at/x",
			District: 1030, Price: p, Area: 60, Rooms: 2, Floor: &floor, OutdoorTypes: []string{"Balkon"}, Outdoor: domain.Yes}
		if _, err := st.Upsert(ctx, l, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	a, err := app.New(ctx, cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	srv, err := New(a, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/", "/?all=1&sort=market", "/listing/1", "/profiles", "/profiles?name=new", "/market", "/admin", "/admin/status", "/status/pill", "/settings", "/settings?profile=other", "/static/app.css"} {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != 200 {
			t.Errorf("GET %s = %d: %s", path, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "<script>x</script>") {
			t.Errorf("GET %s: unescaped HTML", path)
		}
	}
	// htmx partial
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Target", "results")
	srv.ServeHTTP(rec, req)
	if strings.Contains(rec.Body.String(), "<html") || !strings.Contains(rec.Body.String(), "vs. market") {
		t.Errorf("partial render wrong: %.300s", rec.Body.String())
	}
	// profile preview + save
	form := url.Values{"name": {"mine"}, "yaml": {"hard:\n  price_max: 400000\n"}}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest("POST", "/profiles/preview", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	srv.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), "4 active listings") {
		t.Errorf("preview: %s", rec.Body.String())
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest("POST", "/profiles", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Errorf("save = %d %s", rec.Code, rec.Body.String())
	}
}

func newTestServer(t *testing.T) (*Server, *app.App, string) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte("# my settings\nscrape:\n  interval: 6h # keep me\nprofiles:\n  default:\n    hard: {price_max: 400000}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.DB = filepath.Join(dir, "w.db")
	cfg.CacheDir, cfg.ReferencePrices = "", ""
	st, err := store.Open(cfg.DB)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	a, err := app.New(ctx, cfg, st, log, app.Options{ConfigPath: cfgPath})
	if err != nil {
		t.Fatal(err)
	}
	srv, err := New(a, log)
	if err != nil {
		t.Fatal(err)
	}
	return srv, a, cfgPath
}

func post(srv http.Handler, path string, form url.Values) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	srv.ServeHTTP(rec, req)
	return rec
}

// settingsForm returns the form the settings page would submit unchanged.
func settingsForm(t *testing.T, srv http.Handler) url.Values {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest("GET", "/settings", nil))
	if rec.Code != 200 {
		t.Fatalf("GET /settings = %d", rec.Code)
	}
	form := url.Values{}
	body := rec.Body.String()
	// Minimal extraction of input values (text/number/hidden) and checked boxes.
	reInput := regexp.MustCompile(`<input ([^>]*)>`)
	reAttr := regexp.MustCompile(`(\w+)="([^"]*)"`)
	for _, m := range reInput.FindAllStringSubmatch(body, -1) {
		attrs := map[string]string{}
		for _, a := range reAttr.FindAllStringSubmatch(m[1], -1) {
			attrs[a[1]] = html.UnescapeString(a[2])
		}
		if attrs["name"] == "" {
			continue
		}
		if attrs["type"] == "checkbox" {
			if strings.Contains(m[1], " checked") {
				form.Add(attrs["name"], attrs["value"])
			}
			continue
		}
		form.Add(attrs["name"], attrs["value"])
	}
	return form
}

func TestSettingsSave(t *testing.T) {
	srv, a, cfgPath := newTestServer(t)
	form := settingsForm(t, srv)
	if form.Get("soft.transit.lines.U6") != "1" || form.Get("scrape.interval") != "6h" || form.Get("hard.price_max") != "400000" {
		t.Fatalf("form not prefilled: %v", form)
	}
	form.Set("hard.price_max", "550000")
	form["hard.districts"] = []string{"1050", "1060"}
	form.Set("soft.transit.weight", "3")
	form.Set("soft.transit.lines.tram", "0")
	form.Set("soft.keywords.0.label", "quiet")
	form.Set("soft.keywords.0.words", "ruhig, Hoflage")
	form.Set("soft.keywords.0.weight", "1")
	form.Set("scrape.interval", "12h")
	form.Set("listen", "127.0.0.1:9999")
	rec := post(srv, "/settings", form)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("save = %d: %s", rec.Code, rec.Body.String())
	}

	// Applied live.
	p, _, _ := a.Profile("default")
	if p.Hard.PriceMax != 550000 || len(p.Hard.Districts) != 2 || p.Soft.Transit.Weight != 3 ||
		p.Soft.Transit.Lines["tram"] != 0 || len(p.Soft.Transit.Lines) != 1 || len(p.Soft.Keywords) != 1 {
		t.Errorf("profile not applied: %+v", p)
	}
	if a.Config().Scrape.Interval.String() != "12h" {
		t.Errorf("interval = %v", a.Config().Scrape.Interval)
	}
	if r := a.RestartNeeded(); len(r) != 1 || r[0] != "listen" {
		t.Errorf("restart needed = %v", r)
	}
	// Written to the file, comments kept.
	b, _ := os.ReadFile(cfgPath)
	for _, want := range []string{"# my settings", "# keep me", "interval: 12h", "price_max: 550000", "tram: 0", "listen: 127.0.0.1:9999"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("config file lacks %q:\n%s", want, b)
		}
	}
	// And to the database.
	stored, ok, err := app.StoredConfig(context.Background(), a.Store())
	if err != nil || !ok || stored.Profiles["default"].Hard.PriceMax != 550000 {
		t.Errorf("stored config: %v %v", ok, err)
	}

	// Invalid input is rejected and nothing changes.
	form.Set("scrape.min_delay", "100ms")
	form.Set("hard.price_min", "900000")
	rec = post(srv, "/settings", form)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "min_delay") || !strings.Contains(rec.Body.String(), "min (900000) &gt; max") {
		t.Errorf("invalid save = %d: %.2000s", rec.Code, rec.Body.String())
	}
	if p, _, _ := a.Profile("default"); p.Hard.PriceMin != 0 {
		t.Error("invalid settings were applied")
	}
}

func TestScrapeFromUI(t *testing.T) {
	srv, a, _ := newTestServer(t)
	// No portal selected: the run only does address lookups and baselines,
	// so it needs no network.
	rec := post(srv, "/scrape", url.Values{"pick_sources": {"1"}, "no_geocode": {"1"}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("start = %d", rec.Code)
	}
	deadline := time.Now().Add(5 * time.Second)
	for a.Status().Running && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	st := a.Status()
	if st.Running || st.Finished.IsZero() || st.LastError != "" {
		t.Errorf("status after run: %+v", st)
	}
	rec = httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/admin/status?poll=1", nil)
	srv.ServeHTTP(rec, req)
	if rec.Header().Get("HX-Refresh") != "true" || !strings.Contains(rec.Body.String(), "Start search") {
		t.Errorf("finished poll: %v %.300s", rec.Header(), rec.Body.String())
	}
}
