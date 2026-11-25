// Package app wires sources, storage, filtering and market data together:
// it runs the scrape pipeline, manages search profiles and serves ranked
// results to the web UI.
package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"sort"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"apartments/internal/config"
	"apartments/internal/domain"
	"apartments/internal/extract"
	"apartments/internal/filter"
	"apartments/internal/httpx"
	"apartments/internal/market"
	"apartments/internal/source"
	"apartments/internal/store"
)

// App is the application service.
type App struct {
	store *store.Store
	log   *slog.Logger
	http  *httpx.Client // portals: polite rate limit, disk cache
	geo   *httpx.Client // address lookups (data.wien.gv.at)
	life  context.Context

	mu       sync.RWMutex
	cfg      *config.Config // replaced as a whole on change, never mutated
	boot     *config.Config // values in effect at startup (for restart-only settings)
	cfgPath  string         // config file written on changes ("" = database only)
	cfgMod   time.Time      // config file modification time when loaded
	sources  []source.Source
	profiles map[string]*filter.Profile
	yamlSrc  map[string]string
	index    *market.Index
	ref      map[int]float64

	scrapeMu   sync.Mutex // held while a scrape runs
	status     Status
	cancel     context.CancelFunc // cancels the running scrape
	reschedule chan struct{}      // wakes the scheduler after config changes
}

// Options are optional settings for New.
type Options struct {
	// ConfigPath is the YAML file that UI changes are written to. Empty means
	// changes are stored in the database only.
	ConfigPath string
}

// New creates the App and loads profiles and market data. ctx bounds
// background work the App starts (scrapes started from the UI).
func New(ctx context.Context, cfg *config.Config, st *store.Store, log *slog.Logger, opts ...Options) (*App, error) {
	hc := httpx.New(httpx.Options{
		UserAgent: cfg.Scrape.UserAgent,
		MinDelay:  cfg.Scrape.MinDelay.D(),
		CacheDir:  cfg.CacheDir,
		CacheTTL:  cfg.Scrape.CacheTTL.D(),
	}, log)
	geo := httpx.New(httpx.Options{UserAgent: "apartments (personal apartment search)", MinDelay: 250 * time.Millisecond}, log)
	a := &App{cfg: cfg, boot: cfg, store: st, log: log, http: hc, geo: geo, life: ctx,
		reschedule: make(chan struct{}, 1)}
	for _, o := range opts {
		if o.ConfigPath != "" {
			a.cfgPath = o.ConfigPath
			if fi, err := os.Stat(o.ConfigPath); err == nil {
				a.cfgMod = fi.ModTime()
			}
		}
	}
	srcs, err := buildSources(cfg, hc)
	if err != nil {
		return nil, err
	}
	a.sources = srcs
	ref, err := market.LoadReference(cfg.ReferencePrices)
	if err != nil {
		return nil, fmt.Errorf("reference prices: %w", err)
	}
	a.ref = ref
	if err := a.loadProfiles(ctx); err != nil {
		return nil, err
	}
	if err := a.RebuildMarket(ctx); err != nil {
		return nil, err
	}
	return a, nil
}

func buildSources(cfg *config.Config, f source.Fetcher) ([]source.Source, error) {
	var out []source.Source
	for _, name := range source.Names() {
		if sc, ok := cfg.Scrape.Sources[name]; ok && !sc.Enabled {
			continue
		}
		s, err := source.New(name, f)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

// Config returns the current configuration. Treat it as read-only; use
// UpdateConfig to change it.
func (a *App) Config() *config.Config {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.cfg
}

// ConfigPath returns the config file UI changes are written to ("" = none).
func (a *App) ConfigPath() string { return a.cfgPath }

// Store returns the underlying store.
func (a *App) Store() *store.Store { return a.store }

// Sources returns the enabled sources.
func (a *App) Sources() []source.Source {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return slices.Clone(a.sources)
}

// AllSourceNames lists every available source, enabled or not.
func (a *App) AllSourceNames() []string { return source.Names() }

// --- profiles ---

// loadProfiles merges the profiles of the config file with those stored in
// the database. For a profile in both, the more recently saved copy wins, so
// hand edits of the file aren't shadowed by an older UI save.
func (a *App) loadProfiles(ctx context.Context) error {
	cfg := a.Config()
	profiles := map[string]*filter.Profile{}
	src := map[string]string{}
	for name, p := range cfg.Profiles {
		profiles[name] = p
		b, _ := yaml.Marshal(p)
		src[name] = string(b)
	}
	stored, err := a.store.Profiles(ctx)
	if err != nil {
		return err
	}
	for name, sp := range stored {
		if _, inFile := cfg.Profiles[name]; inFile && !a.cfgMod.IsZero() && sp.Updated.Before(a.cfgMod.Truncate(time.Second)) {
			continue
		}
		p, err := ParseProfile(name, sp.YAML)
		if err != nil {
			a.log.Warn("ignoring invalid stored profile", "profile", name, "err", err)
			continue
		}
		profiles[name] = p
		src[name] = sp.YAML
	}
	if len(profiles) == 0 {
		profiles["default"] = &filter.Profile{Name: "default"}
		src["default"] = "hard: {}\nsoft: {}\n"
	}
	a.mu.Lock()
	a.profiles, a.yamlSrc = profiles, src
	a.mu.Unlock()
	return nil
}

// ParseProfile parses and validates a profile from YAML.
func ParseProfile(name, y string) (*filter.Profile, error) {
	var p filter.Profile
	dec := yaml.NewDecoder(bytes.NewReader([]byte(y)))
	dec.KnownFields(true)
	// An empty document (io.EOF) is a valid, empty profile.
	if err := dec.Decode(&p); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	p.Name = name
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return &p, nil
}

// ProfileNames returns profile names, "default" first.
func (a *App) ProfileNames() []string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	names := make([]string, 0, len(a.profiles))
	for n := range a.profiles {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool {
		if (names[i] == "default") != (names[j] == "default") {
			return names[i] == "default"
		}
		return names[i] < names[j]
	})
	return names
}

// Profile returns a profile and its YAML source.
func (a *App) Profile(name string) (*filter.Profile, string, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	p, ok := a.profiles[name]
	return p, a.yamlSrc[name], ok
}

// SaveProfile validates a profile and stores it in the database and the
// config file.
func (a *App) SaveProfile(ctx context.Context, name, y string) (*filter.Profile, error) {
	p, err := ParseProfile(name, y)
	if err != nil {
		return nil, err
	}
	cfg := a.effectiveConfig()
	cfg.Profiles[name] = p
	if _, err := a.UpdateConfig(ctx, cfg); err != nil {
		return nil, err
	}
	// Keep the user's YAML (comments, layout) as the stored source.
	if err := a.store.SaveProfile(ctx, name, y); err != nil {
		return nil, err
	}
	a.mu.Lock()
	a.yamlSrc[name] = y
	a.mu.Unlock()
	p, _, _ = a.Profile(name)
	return p, nil
}

// DeleteProfile removes a profile from the database and the config file.
func (a *App) DeleteProfile(ctx context.Context, name string) error {
	if err := a.store.DeleteProfile(ctx, name); err != nil {
		return err
	}
	cfg := a.effectiveConfig()
	delete(cfg.Profiles, name)
	_, err := a.UpdateConfig(ctx, cfg)
	return err
}

func (a *App) allProfiles() []*filter.Profile {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make([]*filter.Profile, 0, len(a.profiles))
	for _, p := range a.profiles {
		out = append(out, p)
	}
	return out
}

// --- market ---

// RebuildMarket recomputes baselines from stored listings and records today's
// district medians.
func (a *App) RebuildMarket(ctx context.Context) error {
	ls, err := a.store.All(ctx, false)
	if err != nil {
		return err
	}
	a.mu.RLock()
	ref := a.ref
	a.mu.RUnlock()
	ix := market.Build(ls, a.Config().Market.MarketConfig(), time.Now(), ref)
	a.mu.Lock()
	a.index = ix
	a.mu.Unlock()

	day := time.Now().Format(time.DateOnly)
	var snaps []store.Snapshot
	for _, d := range ix.Districts() {
		if d.N > 0 {
			snaps = append(snaps, store.Snapshot{Day: day, District: d.District.Postcode, Median: d.Median, N: d.N})
		}
	}
	return a.store.SaveSnapshots(ctx, snaps)
}

// Market returns the current market index.
func (a *App) Market() *market.Index {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.index
}

// --- results ---

// Scored is a listing with its evaluation.
type Scored struct {
	L      *domain.Listing
	Result filter.Result
	Cmp    market.Comparison
	New    bool
	Dups   []*domain.Listing // same property on other portals
}

// Query controls which results are returned.
type Query struct {
	Profile     string
	IncludeFail bool   // also return listings failing hard filters
	Sort        string // score (default), price, ppm2, market, newest, area
	OnlyNew     bool
	Source      string
}

// Results evaluates all active listings against a profile.
func (a *App) Results(ctx context.Context, q Query) ([]Scored, error) {
	p, _, ok := a.Profile(q.Profile)
	if !ok {
		return nil, fmt.Errorf("unknown profile %q", q.Profile)
	}
	ls, err := a.store.All(ctx, true)
	if err != nil {
		return nil, err
	}
	lastVisit := a.LastVisit(ctx)
	ix := a.Market()
	groups := map[int64][]*domain.Listing{}
	for _, l := range ls {
		if l.GroupID != 0 {
			groups[l.GroupID] = append(groups[l.GroupID], l)
		}
	}
	seenGroup := map[int64]bool{}
	var out []Scored
	for _, l := range ls {
		if q.Source != "" && l.Source != q.Source {
			continue
		}
		if l.GroupID != 0 && q.Source == "" {
			// Show each duplicate group once (represented by its richest member).
			if seenGroup[l.GroupID] {
				continue
			}
			seenGroup[l.GroupID] = true
			l = richest(groups[l.GroupID])
		}
		cmp := ix.Compare(l)
		r := p.Evaluate(l, cmp.Dev())
		if !r.Pass && !q.IncludeFail {
			continue
		}
		s := Scored{L: l, Result: r, Cmp: cmp, New: l.FirstSeen.After(lastVisit)}
		if q.OnlyNew && !s.New {
			continue
		}
		for _, d := range groups[l.GroupID] {
			if d.ID != l.ID {
				s.Dups = append(s.Dups, d)
			}
		}
		out = append(out, s)
	}
	sortResults(out, q.Sort)
	return out, nil
}

// richest picks the group member with the most detail data.
func richest(g []*domain.Listing) *domain.Listing {
	best := g[0]
	for _, l := range g[1:] {
		if len(l.Description) > len(best.Description) {
			best = l
		}
	}
	return best
}

func sortResults(out []Scored, by string) {
	less := map[string]func(a, b Scored) int{
		"price":  func(a, b Scored) int { return cmpFloat(zeroLast(a.L.Price), zeroLast(b.L.Price)) },
		"ppm2":   func(a, b Scored) int { return cmpFloat(zeroLast(a.L.PricePerM2()), zeroLast(b.L.PricePerM2())) },
		"area":   func(a, b Scored) int { return cmpFloat(b.L.Area, a.L.Area) },
		"newest": func(a, b Scored) int { return b.L.FirstSeen.Compare(a.L.FirstSeen) },
		"market": func(a, b Scored) int {
			return cmpFloat(devOr(a.Cmp, 1e9), devOr(b.Cmp, 1e9))
		},
	}[by]
	if less == nil {
		less = func(a, b Scored) int {
			if a.Result.Pass != b.Result.Pass {
				if a.Result.Pass {
					return -1
				}
				return 1
			}
			return cmpFloat(b.Result.Score, a.Result.Score)
		}
	}
	slices.SortStableFunc(out, less)
}

func cmpFloat(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func zeroLast(f float64) float64 {
	if f <= 0 {
		return 1e18
	}
	return f
}

func devOr(c market.Comparison, def float64) float64 {
	if !c.OK {
		return def
	}
	return c.DeviationPct
}

// Listing returns one listing with its evaluation under a profile.
func (a *App) Listing(ctx context.Context, id int64, profile string) (*Scored, []store.PricePoint, error) {
	l, err := a.store.Get(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	p, _, ok := a.Profile(profile)
	if !ok {
		return nil, nil, fmt.Errorf("unknown profile %q", profile)
	}
	cmp := a.Market().Compare(l)
	s := &Scored{L: l, Result: p.Evaluate(l, cmp.Dev()), Cmp: cmp}
	if l.GroupID != 0 {
		all, err := a.store.All(ctx, false)
		if err != nil {
			return nil, nil, err
		}
		for _, d := range all {
			if d.GroupID == l.GroupID && d.ID != l.ID {
				s.Dups = append(s.Dups, d)
			}
		}
	}
	hist, err := a.store.PriceHistory(ctx, id)
	return s, hist, err
}

const kvLastVisit = "last_visit"

// LastVisit returns when the user last marked results as seen.
func (a *App) LastVisit(ctx context.Context) time.Time {
	v, _ := a.store.GetKV(ctx, kvLastVisit)
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return time.Time{}
	}
	return t
}

// MarkSeen resets the "new" markers.
func (a *App) MarkSeen(ctx context.Context) error {
	return a.store.SetKV(ctx, kvLastVisit, time.Now().UTC().Format(time.RFC3339))
}

// Reextract re-runs text feature extraction on all stored listings (no
// network access) and rebuilds market baselines. Useful after improving the
// extraction rules. It returns the number of listings that changed.
func (a *App) Reextract(ctx context.Context) (int, error) {
	ls, err := a.store.All(ctx, false)
	if err != nil {
		return 0, err
	}
	changed := 0
	for _, l := range ls {
		before, _ := json.Marshal(l)
		extract.Enrich(l)
		after, _ := json.Marshal(l)
		if string(before) == string(after) {
			continue
		}
		if err := a.store.UpdateData(ctx, l); err != nil {
			return changed, err
		}
		changed++
	}
	return changed, a.RebuildMarket(ctx)
}
