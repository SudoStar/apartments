package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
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
	srv, err := New(a, slog.New(slog.NewTextHandler(io.Discard, nil)), make(chan struct{}, 1))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/", "/?all=1&sort=market", "/listing/1", "/profiles", "/profiles?name=new", "/market", "/admin", "/admin/status", "/static/app.css"} {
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
