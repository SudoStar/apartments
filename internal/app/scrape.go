package app

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"apartments/internal/config"
	"apartments/internal/domain"
	"apartments/internal/filter"
	"apartments/internal/geocode"
	"apartments/internal/httpx"
	"apartments/internal/source"
	"apartments/internal/store"
)

// staleAfter deactivates listings not seen for this long when a search could
// not be completed (page limit reached).
const staleAfter = 7 * 24 * time.Hour

// geoRetryAfter: failed address lookups are retried after this long.
const geoRetryAfter = 30 * 24 * time.Hour

// ErrBusy is returned when a scrape is already running.
var ErrBusy = errors.New("a scrape is already running")

// ScrapeOptions customize a single scrape run.
type ScrapeOptions struct {
	Sources   []string // empty = all enabled
	MaxPages  int      // 0 = config value
	NoDetail  bool
	NoGeocode bool
}

// Status describes the scraper state.
type Status struct {
	Running    bool
	Cancelling bool
	StartedAt  time.Time
	Finished   time.Time
	LastError  string
	Progress   string // what is happening right now
	Steps      []Step
	NextRun    time.Time // next scheduled run (zero = none)

	// Computed by App.Status while running.
	Percent float64       // 0..100, by estimated time
	ETA     time.Duration // estimated time left
	HasETA  bool
}

// Step is one phase of a scrape run: a source's search pages, its detail
// pages, or address lookups. Done and Total count requests; Total may be an
// estimate (from previous runs) until the step knows better.
type Step struct {
	Name      string
	State     string // pending, running, done, skipped, failed
	Done      int
	Total     int
	Estimated bool

	// lane groups the steps of one source: lanes run in parallel, the steps
	// within a lane one after another. Steps without a lane run after all
	// lanes have finished.
	lane     string
	kind     string        // "scrape" or "geo": steps of a lane and kind share a request rate
	prior    time.Duration // expected time per request before measuring
	note     string        // what the step is doing right now
	started  time.Time
	finished time.Time
}

// Fraction returns Done/Total clamped to 0..1.
func (s Step) Fraction() float64 {
	if s.Total <= 0 {
		if s.State == "done" {
			return 1
		}
		return 0
	}
	return min(1, float64(s.Done)/float64(s.Total))
}

// Status returns the scraper status, with progress and time left estimated
// from the request rate measured so far.
func (a *App) Status() Status {
	a.mu.RLock()
	st := a.status
	st.Steps = slices.Clone(a.status.Steps)
	a.mu.RUnlock()
	if st.Running {
		st.Percent, st.ETA, st.HasETA = estimate(st.Steps, time.Now())
		var notes []string
		for _, s := range st.Steps {
			if s.State == "running" && s.note != "" {
				notes = append(notes, s.note)
			}
		}
		if len(notes) > 0 {
			st.Progress = strings.Join(notes, "; ")
		}
	}
	return st
}

// estimate computes overall progress and time left. Each step's remaining
// requests are multiplied by the measured time per request of its lane and
// kind (once a few requests are done), else by its prior. Lanes run in
// parallel, so the slowest lane sets the time left, plus the steps that run
// after the lanes.
func estimate(steps []Step, now time.Time) (pct float64, eta time.Duration, ok bool) {
	type acc struct {
		elapsed time.Duration
		n       int
	}
	rates := map[string]*acc{}
	var first time.Time
	for _, s := range steps {
		if s.started.IsZero() {
			continue
		}
		if first.IsZero() || s.started.Before(first) {
			first = s.started
		}
		end := s.finished
		if end.IsZero() {
			end = now
		}
		key := s.lane + "/" + s.kind
		r := rates[key]
		if r == nil {
			r = &acc{}
			rates[key] = r
		}
		r.elapsed += end.Sub(s.started)
		r.n += s.Done
	}
	laneLeft := map[string]time.Duration{}
	var after time.Duration
	for _, s := range steps {
		if s.State != "pending" && s.State != "running" {
			continue
		}
		per := s.prior
		if r := rates[s.lane+"/"+s.kind]; r != nil && r.n >= 3 {
			per = r.elapsed / time.Duration(r.n)
		}
		left := time.Duration(max(0, s.Total-s.Done)) * per
		if s.lane == "" {
			after += left
		} else {
			laneLeft[s.lane] += left
		}
	}
	remaining := after
	if len(laneLeft) > 0 {
		remaining += slices.Max(slices.Collect(maps.Values(laneLeft)))
	}
	var elapsed time.Duration
	if !first.IsZero() {
		elapsed = now.Sub(first)
	}
	if elapsed+remaining <= 0 {
		return 0, 0, false
	}
	pct = float64(elapsed) / float64(elapsed+remaining) * 100
	return min(pct, 99), remaining, true
}

func (a *App) setStatus(f func(*Status)) {
	a.mu.Lock()
	f(&a.status)
	a.mu.Unlock()
}

func (a *App) step(i int, f func(*Step)) {
	a.setStatus(func(s *Status) {
		if i >= 0 && i < len(s.Steps) {
			f(&s.Steps[i])
		}
	})
}

// note sets what step i is doing right now (shown while it runs).
func (a *App) note(i int, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	a.step(i, func(s *Step) { s.note = msg })
}

func (a *App) startStep(i int) {
	a.step(i, func(s *Step) { s.State, s.started = "running", time.Now() })
}

func (a *App) endStep(i int, err error) {
	a.step(i, func(s *Step) {
		s.finished = time.Now()
		switch {
		case err != nil:
			s.State = "failed"
		default:
			s.State = "done"
			s.Total, s.Estimated = s.Done, false
		}
	})
}

// StartScrape starts a scrape in the background and returns immediately.
// It returns ErrBusy if one is already running.
func (a *App) StartScrape(opts ScrapeOptions) error {
	if !a.scrapeMu.TryLock() {
		return ErrBusy
	}
	srcs := a.beginRun(opts)
	go func() {
		defer a.scrapeMu.Unlock()
		if err := a.scrapeLocked(a.life, opts, srcs); err != nil && !errors.Is(err, context.Canceled) {
			a.log.Error("scrape", "err", err)
		}
	}()
	return nil
}

// Cancel stops the running scrape (if any). Listings fetched so far are kept.
func (a *App) Cancel() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cancel != nil && a.status.Running {
		a.status.Cancelling = true
		a.cancel()
	}
}

// Scrape runs the full pipeline once and waits for it: search all sources,
// upsert listings, fetch details for candidates, geocode addresses,
// deduplicate, and rebuild market baselines.
func (a *App) Scrape(ctx context.Context, opts ScrapeOptions) error {
	if !a.scrapeMu.TryLock() {
		return ErrBusy
	}
	defer a.scrapeMu.Unlock()
	return a.scrapeLocked(ctx, opts, a.beginRun(opts))
}

func (a *App) selectedSources(opts ScrapeOptions) []source.Source {
	var out []source.Source
	for _, src := range a.Sources() {
		if len(opts.Sources) == 0 || slices.Contains(opts.Sources, src.Name()) {
			out = append(out, src)
		}
	}
	return out
}

// beginRun marks the run as started and plans its steps, estimating their
// size from the previous successful run of each source. It returns the
// sources to scrape, in step order.
func (a *App) beginRun(opts ScrapeOptions) []source.Source {
	cfg := a.Config()
	maxPages := opts.MaxPages
	if maxPages <= 0 {
		maxPages = cfg.Scrape.MaxPages
	}
	districts := config.ScrapeDistricts(cfg.Scrape.Districts, a.allProfiles())
	last := map[string]store.Run{}
	if runs, err := a.store.RecentRuns(a.life, 50); err == nil {
		for _, r := range runs {
			if _, ok := last[r.Source]; !ok && r.Error == "" && !r.FinishedAt.IsZero() {
				last[r.Source] = r
			}
		}
	}
	perReq := cfg.Scrape.MinDelay.D()*5/4 + 400*time.Millisecond
	var steps []Step
	srcs := a.selectedSources(opts)
	for _, src := range srcs {
		pages, details := 5, 30
		if src.Name() == "derstandard" {
			pages = 3 * max(1, len(districts))
		}
		if r, ok := last[src.Name()]; ok {
			pages, details = max(1, r.Pages), r.Details
		}
		if src.Name() != "derstandard" {
			pages = min(pages, maxPages)
		}
		steps = append(steps, Step{Name: src.Label() + " · result pages", State: "pending", Total: pages, Estimated: true, lane: src.Name(), kind: "scrape", prior: perReq})
		ds := Step{Name: src.Label() + " · detail pages", State: "pending", Total: min(details, cfg.Scrape.DetailMaxPerRun), Estimated: true, lane: src.Name(), kind: "scrape", prior: perReq}
		if opts.NoDetail {
			ds.State, ds.Total = "skipped", 0
		}
		steps = append(steps, ds)
	}
	gs := Step{Name: "address lookups (public transport)", State: "pending", Estimated: true, kind: "geo", prior: 400 * time.Millisecond}
	if opts.NoGeocode || !cfg.Scrape.Geocode {
		gs.State = "skipped"
	}
	steps = append(steps, gs)
	a.setStatus(func(s *Status) {
		*s = Status{Running: true, StartedAt: time.Now(), Finished: s.Finished, NextRun: s.NextRun, Steps: steps, Progress: "starting"}
	})
	return srcs
}

func (a *App) scrapeLocked(parent context.Context, opts ScrapeOptions, srcs []source.Source) (err error) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	a.mu.Lock()
	a.cancel = cancel
	a.mu.Unlock()
	defer func() {
		a.http.PruneCache()
		cancelled := ctx.Err() != nil && parent.Err() == nil
		a.mu.Lock()
		a.cancel = nil
		s := &a.status
		s.Running, s.Cancelling = false, false
		s.Finished = time.Now()
		s.Progress = ""
		s.LastError = ""
		switch {
		case cancelled:
			s.LastError = "cancelled; listings fetched so far were kept"
		case err != nil:
			s.LastError = err.Error()
		}
		for i := range s.Steps {
			if s.Steps[i].State == "pending" || s.Steps[i].State == "running" {
				s.Steps[i].State = "skipped"
			}
		}
		a.mu.Unlock()
	}()

	// Sources run in parallel: each talks to its own host, and the HTTP
	// client rate-limits per host, so no site sees more requests than when
	// they run one after another. One source failing does not stop the others.
	errs := make([]error, len(srcs))
	var wg sync.WaitGroup
	for i, src := range srcs {
		wg.Go(func() {
			if err := a.scrapeSource(ctx, src, opts, 2*i); err != nil {
				a.log.Error("scrape failed", "source", src.Name(), "err", err)
				errs[i] = fmt.Errorf("%s: %w", src.Name(), err)
				// Steps the source never reached won't run; don't count
				// them towards the time left while other sources finish.
				for j := 2 * i; j < 2*i+2; j++ {
					a.step(j, func(s *Step) {
						if s.State == "pending" {
							s.State = "skipped"
						}
					})
				}
			}
		})
	}
	wg.Wait()
	geoStep := 2 * len(srcs)
	if ctx.Err() == nil && !opts.NoGeocode && a.Config().Scrape.Geocode {
		if err := a.geocodeCandidates(ctx, geoStep); err != nil && ctx.Err() == nil {
			errs = append(errs, fmt.Errorf("geocode: %w", err))
		}
	}
	// Even after a cancel, group duplicates and refresh baselines for what
	// was fetched.
	bg := context.WithoutCancel(ctx)
	a.setStatus(func(s *Status) { s.Progress = "updating market baselines" })
	if err := a.dedup(bg); err != nil {
		errs = append(errs, fmt.Errorf("dedup: %w", err))
	}
	if err := a.RebuildMarket(bg); err != nil {
		errs = append(errs, fmt.Errorf("market: %w", err))
	}
	if ctx.Err() != nil && parent.Err() == nil {
		return context.Canceled
	}
	return errors.Join(errs...)
}

// scrapeSource runs one source; its steps are stepBase (search) and
// stepBase+1 (details).
func (a *App) scrapeSource(ctx context.Context, src source.Source, opts ScrapeOptions, stepBase int) (err error) {
	cfg := a.Config()
	start := time.Now()
	runID, err := a.store.StartRun(ctx, src.Name(), start)
	if err != nil {
		return err
	}
	run := &store.Run{ID: runID, Source: src.Name(), StartedAt: start}
	defer func() {
		run.FinishedAt = time.Now()
		if ctx.Err() != nil && run.Error == "" {
			run.Error = "cancelled"
		}
		// Record the outcome even if ctx was cancelled.
		if err := a.store.FinishRun(context.WithoutCancel(ctx), run); err != nil {
			a.log.Error("record run", "err", err)
		}
	}()

	profiles := a.allProfiles()
	districts := config.ScrapeDistricts(cfg.Scrape.Districts, profiles)
	maxPages := opts.MaxPages
	if maxPages <= 0 {
		maxPages = cfg.Scrape.MaxPages
	}
	a.log.Info("scraping", "source", src.Name(), "districts", districts, "max_pages", maxPages)

	a.startStep(stepBase)
	var candidates []*domain.Listing
	q := source.Query{Districts: districts, MaxPages: maxPages, OnTotal: func(pages int) {
		a.step(stepBase, func(s *Step) { s.Total, s.Estimated = max(pages, s.Done), false })
	}}
	stats, err := src.Search(ctx, q, func(page int, ls []domain.Listing) error {
		a.step(stepBase, func(s *Step) {
			s.Done++
			s.Total = max(s.Total, s.Done)
		})
		a.note(stepBase, "%s: result page %d", src.Label(), page)
		for i := range ls {
			l := &ls[i]
			res, err := a.store.Upsert(ctx, l, time.Now())
			if err != nil {
				return err
			}
			if res.New {
				run.New++
			} else {
				run.Updated++
			}
			if a.needsDetail(cfg, l, res, profiles) {
				cp := *l
				candidates = append(candidates, &cp)
			}
		}
		return nil
	})
	run.Pages, run.Found = stats.Pages, stats.Found
	a.step(stepBase, func(s *Step) { s.Done = max(s.Done, stats.Pages) })
	a.endStep(stepBase, err)
	if err != nil {
		run.Error = err.Error()
		return err
	}
	// A complete search tells us exactly which listings vanished. Otherwise
	// (page limit hit) fall back to a staleness cutoff so removed listings
	// still disappear eventually.
	cutoff := start.Add(-staleAfter)
	if stats.Complete {
		cutoff = start
	}
	n, err := a.store.MarkInactive(ctx, src.Name(), districts, cutoff)
	if err != nil {
		return err
	}
	if n > 0 {
		a.log.Info("marked inactive", "source", src.Name(), "count", n, "complete", stats.Complete)
	}

	if !opts.NoDetail {
		run.Details, err = a.fetchDetails(ctx, cfg, src, candidates, stepBase+1)
		a.endStep(stepBase+1, err)
		if err != nil {
			run.Error = err.Error()
			return err
		}
	}
	a.log.Info("scraped", "source", src.Name(), "pages", run.Pages, "found", run.Found,
		"new", run.New, "details", run.Details, "complete", stats.Complete, "took", time.Since(start).Round(time.Second))
	return nil
}

// needsDetail decides whether a detail page is worth fetching: only for
// listings that pass some profile's hard filters (based on search data) and
// whose details are missing, stale, or whose price changed.
func (a *App) needsDetail(cfg *config.Config, l *domain.Listing, res store.UpsertResult, profiles []*filter.Profile) bool {
	fresh := !l.DetailFetched.IsZero() && l.DetailFetched.Unix() > 0 &&
		time.Since(l.DetailFetched) < cfg.Scrape.DetailMaxAge.D()
	if fresh && !res.PriceChanged {
		return false
	}
	return passesAny(l, profiles)
}

func passesAny(l *domain.Listing, profiles []*filter.Profile) bool {
	for _, p := range profiles {
		if p.Evaluate(l, nil).Pass {
			return true
		}
	}
	return false
}

func (a *App) fetchDetails(ctx context.Context, cfg *config.Config, src source.Source, ls []*domain.Listing, stepIdx int) (int, error) {
	limit := cfg.Scrape.DetailMaxPerRun
	if len(ls) > limit {
		a.log.Info("detail limit reached; remaining listings will be fetched next run",
			"source", src.Name(), "candidates", len(ls), "limit", limit)
		ls = ls[:limit]
	}
	a.step(stepIdx, func(s *Step) { s.Total, s.Estimated = len(ls), false })
	a.startStep(stepIdx)
	n := 0
	for i, l := range ls {
		a.note(stepIdx, "%s: detail page %d of %d", src.Label(), i+1, len(ls))
		err := src.Detail(ctx, l)
		a.step(stepIdx, func(s *Step) { s.Done = i + 1 })
		if err != nil {
			if ctx.Err() != nil {
				return n, ctx.Err()
			}
			if httpx.IsNotFound(err) {
				continue // listing removed meanwhile
			}
			a.log.Warn("detail failed", "url", l.URL, "err", err)
			if httpx.IsBlocked(err) {
				return n, fmt.Errorf("stopping detail fetches: %w", err)
			}
			continue
		}
		l.DetailFetched = time.Now()
		if _, err := a.store.Upsert(ctx, l, time.Now()); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// geocodeCandidates looks up coordinates for listings without any that
// pass some profile's hard filters and state a street address. Lookups are
// cached, so each street is queried once.
func (a *App) geocodeCandidates(ctx context.Context, stepIdx int) error {
	ls, err := a.store.All(ctx, true)
	if err != nil {
		return err
	}
	profiles := a.allProfiles()
	type job struct {
		l *domain.Listing
		q string
	}
	var todo []job
	for _, l := range ls {
		if l.HasLocation() || l.District == 0 {
			continue
		}
		q, ok := geocode.Query(l.Address)
		if !ok || !passesAny(l, profiles) {
			continue
		}
		todo = append(todo, job{l, q})
	}
	a.step(stepIdx, func(s *Step) { s.Total, s.Estimated = len(todo), false })
	a.startStep(stepIdx)
	failures, located := 0, 0
	for i, j := range todo {
		a.note(stepIdx, "address lookup %d of %d", i+1, len(todo))
		key := geocode.CacheKey(j.q, j.l.District)
		e, cached, err := a.store.Geocode(ctx, key)
		if err != nil {
			return err
		}
		if !cached || (!e.Found && time.Since(e.FetchedAt) > geoRetryAfter) {
			res, found, err := geocode.Lookup(ctx, a.geo, j.q, j.l.District)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				a.log.Warn("address lookup failed", "address", j.q, "err", err)
				if failures++; failures >= 5 {
					a.endStep(stepIdx, err)
					return fmt.Errorf("address service unavailable: %w", err)
				}
				continue
			}
			e = store.GeoEntry{Found: found, Lat: res.Lat, Lon: res.Lon, Precision: res.Precision,
				Uncertainty: res.Uncertainty, FetchedAt: time.Now()}
			if err := a.store.SaveGeocode(ctx, key, e); err != nil {
				return err
			}
		}
		a.step(stepIdx, func(s *Step) { s.Done = i + 1 })
		if !e.Found {
			continue
		}
		j.l.Lat, j.l.Lon, j.l.GeoPrecision, j.l.GeoUncertainty = e.Lat, e.Lon, e.Precision, e.Uncertainty
		if err := a.store.UpdateData(ctx, j.l); err != nil {
			return err
		}
		located++
	}
	a.endStep(stepIdx, nil)
	a.log.Info("geocoded", "candidates", len(todo), "located", located)
	return nil
}

func (a *App) dedup(ctx context.Context) error {
	ls, err := a.store.All(ctx, true)
	if err != nil {
		return err
	}
	groups := findDuplicates(ls)
	a.log.Info("dedup", "listings_in_groups", len(groups))
	return a.store.SetGroups(ctx, groups)
}

// RunScheduler scrapes every scrape.interval until ctx is cancelled. The
// interval is re-read whenever the configuration changes; 0 disables
// automatic runs (manual runs via StartScrape still work).
func (a *App) RunScheduler(ctx context.Context) {
	if a.Config().Scrape.RunOnStart {
		a.runLogged(ctx)
	}
	base := time.Now()
	for {
		interval := a.Config().Scrape.Interval.D()
		var timer *time.Timer
		var fire <-chan time.Time
		if interval > 0 {
			if f := a.Status().Finished; f.After(base) {
				base = f
			}
			next := base.Add(interval)
			timer = time.NewTimer(time.Until(next))
			fire = timer.C
			a.setStatus(func(s *Status) { s.NextRun = next })
			a.log.Info("next scheduled scrape", "at", next.Format(time.DateTime))
		} else {
			a.setStatus(func(s *Status) { s.NextRun = time.Time{} })
		}
		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return
		case <-fire:
			a.runLogged(ctx)
			base = time.Now()
		case <-a.reschedule:
			if timer != nil {
				timer.Stop()
			}
		}
	}
}

func (a *App) runLogged(ctx context.Context) {
	if err := a.Scrape(ctx, ScrapeOptions{}); err != nil && !errors.Is(err, context.Canceled) {
		a.log.Error("scheduled scrape", "err", err)
	}
}
