package app

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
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

func TestEstimate(t *testing.T) {
	now := time.Now()
	steps := []Step{
		// 10 pages done in 30 s → 3 s/request measured for "scrape".
		{Name: "a · result pages", State: "done", Done: 10, Total: 10, lane: "a", kind: "scrape", prior: time.Second,
			started: now.Add(-40 * time.Second), finished: now.Add(-10 * time.Second)},
		{Name: "a · detail pages", State: "running", Done: 2, Total: 12, lane: "a", kind: "scrape", prior: time.Second,
			started: now.Add(-10 * time.Second)},
		{Name: "geo", State: "pending", Total: 0, Estimated: true, kind: "geo", prior: time.Second},
	}
	pct, eta, ok := estimate(steps, now)
	// Measured: 40 s for 12 requests → 3.33 s each; 10 remaining → ~33 s.
	if !ok || eta < 30*time.Second || eta > 36*time.Second {
		t.Errorf("eta = %v", eta)
	}
	if pct < 50 || pct > 60 {
		t.Errorf("pct = %v", pct)
	}
}

func TestEstimateParallel(t *testing.T) {
	now := time.Now()
	steps := []Step{
		// Lane a: 10 requests in 20 s (2 s each), 5 left → 10 s.
		{Name: "a · result pages", State: "running", Done: 10, Total: 15, lane: "a", kind: "scrape", prior: time.Second,
			started: now.Add(-20 * time.Second)},
		{Name: "a · detail pages", State: "pending", lane: "a", kind: "scrape", prior: time.Second},
		// Lane b, running at the same time: 4 requests in 20 s (5 s each), 6 left → 30 s.
		{Name: "b · result pages", State: "running", Done: 4, Total: 10, lane: "b", kind: "scrape", prior: time.Second,
			started: now.Add(-20 * time.Second)},
		// After both lanes: 10 lookups at 1 s.
		{Name: "geo", State: "pending", Total: 10, kind: "geo", prior: time.Second},
	}
	pct, eta, ok := estimate(steps, now)
	// Slowest lane (30 s) plus geo (10 s); elapsed is wall-clock time (20 s).
	if !ok || eta != 40*time.Second {
		t.Errorf("eta = %v, want 40s", eta)
	}
	if want := 100 * 20.0 / 60; pct < want-0.1 || pct > want+0.1 {
		t.Errorf("pct = %v, want %v", pct, want)
	}
}

// meetSource's Search waits until every source sharing its counter has
// entered Search, so it only succeeds when sources run concurrently.
type meetSource struct {
	fakeSource
	in   *atomic.Int32
	want int32
	all  chan struct{}
}

func (m *meetSource) Search(ctx context.Context, q source.Query, fn source.PageFunc) (source.Stats, error) {
	if m.in.Add(1) == m.want {
		close(m.all)
	}
	select {
	case <-m.all:
	case <-time.After(3 * time.Second):
		return source.Stats{}, fmt.Errorf("%s: other sources did not run concurrently", m.name)
	}
	return m.fakeSource.Search(ctx, q, fn)
}

func TestSourcesRunInParallel(t *testing.T) {
	in, all := &atomic.Int32{}, make(chan struct{})
	var srcs []source.Source
	for _, name := range []string{"s1", "s2", "s3"} {
		srcs = append(srcs, &meetSource{fakeSource: fakeSource{name: name,
			listings: []domain.Listing{lst(name, "a", 1030, 300000, 60)}}, in: in, want: 3, all: all})
	}
	a := newTestApp(t, srcs...)
	if err := a.Scrape(context.Background(), ScrapeOptions{NoGeocode: true}); err != nil {
		t.Fatal(err)
	}
	if ls, _ := a.store.All(context.Background(), true); len(ls) != 3 {
		t.Errorf("listings = %d, want 3", len(ls))
	}
	for _, s := range a.Status().Steps {
		if s.State != "done" && s.State != "skipped" {
			t.Errorf("step %q ended %s", s.Name, s.State)
		}
	}
}

// slowSource blocks in Search until its context is cancelled.
type slowSource struct{ fakeSource }

func (s *slowSource) Search(ctx context.Context, q source.Query, fn source.PageFunc) (source.Stats, error) {
	q.ReportTotal(7)
	if err := fn(1, []domain.Listing{lst(s.name, "p1", 1030, 300000, 60)}); err != nil {
		return source.Stats{}, err
	}
	<-ctx.Done()
	return source.Stats{Pages: 1}, ctx.Err()
}

func TestStartAndCancel(t *testing.T) {
	src := &slowSource{fakeSource{name: "slow"}}
	a := newTestApp(t, src)
	a.life = context.Background()
	if err := a.StartScrape(ScrapeOptions{NoGeocode: true}); err != nil {
		t.Fatal(err)
	}
	if err := a.StartScrape(ScrapeOptions{}); err != ErrBusy {
		t.Errorf("second start: %v, want ErrBusy", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		st := a.Status()
		if len(st.Steps) > 0 && st.Steps[0].Done == 1 && st.Steps[0].Total == 7 && !st.Steps[0].Estimated {
			if !st.Running || !st.HasETA {
				t.Errorf("status while running: %+v", st)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("progress not reported: %+v", st)
		}
		time.Sleep(5 * time.Millisecond)
	}
	a.Cancel()
	for a.Status().Running && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	st := a.Status()
	if st.Running || !strings.Contains(st.LastError, "cancelled") {
		t.Errorf("after cancel: %+v", st)
	}
	// The page fetched before cancelling was kept.
	if ls, _ := a.store.All(context.Background(), true); len(ls) != 1 {
		t.Errorf("listings kept = %d, want 1", len(ls))
	}
	if runs, _ := a.store.RecentRuns(context.Background(), 1); len(runs) != 1 || runs[0].Error == "" {
		t.Errorf("run not recorded as cancelled: %+v", runs)
	}
}

func TestProfileFileVsDatabase(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	write := func(price int) {
		y := fmt.Sprintf("profiles:\n  default:\n    hard: {price_max: %d}\n", price)
		if err := os.WriteFile(cfgPath, []byte(y), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	open := func() *App {
		cfg, err := config.Load(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		cfg.DB, cfg.CacheDir, cfg.ReferencePrices = filepath.Join(dir, "t.db"), "", ""
		st, err := store.Open(cfg.DB)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		a, err := New(ctx, cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil)), Options{ConfigPath: cfgPath})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	write(400000)
	a := open()
	if _, err := a.SaveProfile(ctx, "default", "hard: {price_max: 500000}\n"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(cfgPath); !strings.Contains(string(b), "500000") {
		t.Errorf("UI save not written to file:\n%s", b)
	}
	// A later hand edit of the file wins over the older database copy.
	time.Sleep(1100 * time.Millisecond)
	write(600000)
	b := open()
	if p, _, _ := b.Profile("default"); p.Hard.PriceMax != 600000 {
		t.Errorf("price_max = %v, want the file's 600000", p.Hard.PriceMax)
	}
}

// failSource fails its search.
type failSource struct{ fakeSource }

func (f *failSource) Search(context.Context, source.Query, source.PageFunc) (source.Stats, error) {
	return source.Stats{}, fmt.Errorf("%s: search failed", f.name)
}

// A failed source's detail step must not stay pending, and so count towards
// the time left, while other sources are still running.
func TestFailedSourceSkipsDetails(t *testing.T) {
	a := newTestApp(t, &failSource{fakeSource{name: "bad"}}, &slowSource{fakeSource{name: "slow"}})
	a.life = context.Background()
	if err := a.StartScrape(ScrapeOptions{NoGeocode: true}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		st := a.Status()
		if st.Running && st.Steps[0].State == "failed" && st.Steps[1].State == "skipped" &&
			st.Steps[2].State == "running" && st.Steps[3].State == "pending" {
			break
		}
		if time.Now().After(deadline) {
			t.Errorf("steps while the other source runs: %+v", st.Steps)
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	a.Cancel()
	for a.Status().Running && time.Now().Before(deadline.Add(3*time.Second)) {
		time.Sleep(5 * time.Millisecond)
	}
}
