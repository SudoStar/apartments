package app

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"apartments/internal/config"
	"apartments/internal/domain"
	"apartments/internal/filter"
	"apartments/internal/source"
	"apartments/internal/store"
)

// fakeSource returns a fixed set of listings and records detail requests.
type fakeSource struct {
	name     string
	listings []domain.Listing
	details  map[string]domain.Listing
	detailed []string
}

func (f *fakeSource) Name() string  { return f.name }
func (f *fakeSource) Label() string { return f.name }
func (f *fakeSource) Search(_ context.Context, _ source.Query, fn source.PageFunc) (source.Stats, error) {
	ls := append([]domain.Listing(nil), f.listings...)
	return source.Stats{Pages: 1, Found: len(ls), Complete: true}, fn(1, ls)
}
func (f *fakeSource) Detail(_ context.Context, l *domain.Listing) error {
	f.detailed = append(f.detailed, l.ExternalID)
	if d, ok := f.details[l.ExternalID]; ok {
		l.Merge(&d)
	}
	return nil
}

func newTestApp(t *testing.T, srcs ...source.Source) *App {
	t.Helper()
	cfg := config.Default()
	cfg.DB = filepath.Join(t.TempDir(), "test.db")
	cfg.CacheDir = ""
	cfg.ReferencePrices = ""
	cfg.Market.MinSample = 2
	cfg.Profiles = map[string]*filter.Profile{
		"default": {Name: "default",
			Hard: filter.Hard{Districts: []int{1030}, PriceMax: 500000},
			Soft: filter.Soft{Outdoor: filter.Pref{Weight: 1}, BelowMarket: filter.MarketPref{Weight: 1}}},
	}
	st, err := store.Open(cfg.DB)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	a, err := New(context.Background(), cfg, st, log)
	if err != nil {
		t.Fatal(err)
	}
	a.sources = srcs
	return a
}

func lst(src, id string, district int, price, area float64) domain.Listing {
	return domain.Listing{Source: src, ExternalID: id, Title: id, URL: "https://example.invalid/" + id,
		District: district, Price: price, Area: area, Rooms: 2}
}

func TestPipeline(t *testing.T) {
	ctx := context.Background()
	wh := &fakeSource{name: "wh", listings: []domain.Listing{
		lst("wh", "a", 1030, 400000, 70),  // candidate
		lst("wh", "b", 1030, 900000, 100), // too expensive → no detail
		lst("wh", "c", 1030, 300000, 60),
		lst("wh", "gone", 1030, 350000, 55),
	}, details: map[string]domain.Listing{
		"a": {Description: "Schöner Balkon", Outdoor: domain.Yes, OutdoorTypes: []string{"Balkon"}},
	}}
	ds := &fakeSource{name: "ds", listings: []domain.Listing{
		lst("ds", "x", 1030, 401000, 70.5), // same flat as wh/a
	}}
	a := newTestApp(t, wh, ds)

	if err := a.Scrape(ctx, ScrapeOptions{}); err != nil {
		t.Fatal(err)
	}
	if len(wh.detailed) != 3 { // a, c, gone pass hard filters; b does not
		t.Errorf("detail requests = %v, want a, c, gone", wh.detailed)
	}

	res, err := a.Results(ctx, Query{Profile: "default"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 3 { // a+x merged, c, gone
		t.Fatalf("got %d results, want 3", len(res))
	}
	var merged *Scored
	for i := range res {
		if len(res[i].Dups) > 0 {
			merged = &res[i]
		}
	}
	if merged == nil || merged.L.Source != "wh" || merged.L.Description == "" {
		t.Fatalf("duplicate group not merged to the richer listing: %+v", res)
	}
	if !merged.Cmp.OK {
		t.Error("expected a market baseline")
	}

	// Second run: price drop for c, "gone" disappeared, details for a are fresh.
	wh.detailed = nil
	wh.listings = []domain.Listing{lst("wh", "a", 1030, 400000, 70), lst("wh", "b", 1030, 900000, 100), lst("wh", "c", 1030, 280000, 60)}
	time.Sleep(1100 * time.Millisecond) // timestamps have second resolution
	if err := a.Scrape(ctx, ScrapeOptions{}); err != nil {
		t.Fatal(err)
	}
	if len(wh.detailed) != 1 || wh.detailed[0] != "c" {
		t.Errorf("second run detail requests = %v, want only c (price changed)", wh.detailed)
	}
	res, _ = a.Results(ctx, Query{Profile: "default"})
	for _, r := range res {
		if r.L.ExternalID == "gone" {
			t.Error("vanished listing should be inactive")
		}
		if r.L.ExternalID == "c" && r.L.PriceDrop() != 20000 {
			t.Errorf("price drop = %v, want 20000", r.L.PriceDrop())
		}
		if r.L.ExternalID == "a" && r.L.Description == "" {
			t.Error("detail data lost after search-page update")
		}
	}
}

func TestProfiles(t *testing.T) {
	ctx := context.Background()
	a := newTestApp(t)
	if _, err := a.SaveProfile(ctx, "x", "hard:\n  districts: [1035]\n"); err == nil {
		t.Error("expected validation error for invalid district")
	}
	if _, err := a.SaveProfile(ctx, "x", "hard:\n  unknown_field: 1\n"); err == nil {
		t.Error("expected error for unknown field")
	}
	if _, err := a.SaveProfile(ctx, "x", "hard:\n  districts: [1040]\n"); err != nil {
		t.Fatal(err)
	}
	if p, _, ok := a.Profile("x"); !ok || p.Hard.Districts[0] != 1040 {
		t.Error("profile not saved")
	}
	if names := a.ProfileNames(); names[0] != "default" || len(names) != 2 {
		t.Errorf("names = %v", names)
	}
}

func TestDedupRules(t *testing.T) {
	mk := func(id int64, src string, price, area float64, project bool) *domain.Listing {
		return &domain.Listing{ID: id, Source: src, District: 1030, Price: price, Area: area, Rooms: 2, Project: project}
	}
	g := findDuplicates([]*domain.Listing{
		mk(1, "wh", 400000, 70, false), mk(2, "ds", 405000, 70.8, false), // dup (1.2 % / 0.8 m²)
		mk(3, "wh", 400000, 70, false),                               // same source as 1: not a cross-portal dup of 1, but dup of 2
		mk(4, "ds", 450000, 70, false),                               // price too different
		mk(5, "wh", 300000, 50, true), mk(6, "ds", 301000, 50, true), // project units need exact price
	})
	if g[1] != 1 || g[2] != 1 || g[3] != 1 {
		t.Errorf("groups = %v", g)
	}
	if _, ok := g[4]; ok {
		t.Error("4 should not be grouped")
	}
	if _, ok := g[5]; ok {
		t.Error("project units with different prices should not be grouped")
	}
}
