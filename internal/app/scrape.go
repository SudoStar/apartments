package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"apartments/internal/config"
	"apartments/internal/domain"
	"apartments/internal/filter"
	"apartments/internal/httpx"
	"apartments/internal/source"
	"apartments/internal/store"
)

// staleAfter deactivates listings not seen for this long when a search could
// not be completed (page limit reached).
const staleAfter = 7 * 24 * time.Hour

// ErrBusy is returned when a scrape is already running.
var ErrBusy = errors.New("a scrape is already running")

// ScrapeOptions customize a single scrape run.
type ScrapeOptions struct {
	Sources  []string // empty = all enabled
	MaxPages int      // 0 = config value
	NoDetail bool
}

// Status returns the scraper status.
func (a *App) Status() Status {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.status
}

func (a *App) setStatus(f func(*Status)) {
	a.mu.Lock()
	f(&a.status)
	a.mu.Unlock()
}

// Scrape runs the full pipeline once: search all sources, upsert listings,
// fetch details for candidates, deduplicate, and rebuild market baselines.
func (a *App) Scrape(ctx context.Context, opts ScrapeOptions) error {
	if !a.scrapeMu.TryLock() {
		return ErrBusy
	}
	defer a.scrapeMu.Unlock()
	a.setStatus(func(s *Status) { *s = Status{Running: true, StartedAt: time.Now(), Finished: s.Finished} })

	var errs []error
	for _, src := range a.sources {
		if len(opts.Sources) > 0 && !slices.Contains(opts.Sources, src.Name()) {
			continue
		}
		if err := a.scrapeSource(ctx, src, opts); err != nil {
			a.log.Error("scrape failed", "source", src.Name(), "err", err)
			errs = append(errs, fmt.Errorf("%s: %w", src.Name(), err))
		}
		if ctx.Err() != nil {
			break
		}
	}
	if ctx.Err() == nil {
		if err := a.dedup(ctx); err != nil {
			errs = append(errs, fmt.Errorf("dedup: %w", err))
		}
		if err := a.RebuildMarket(ctx); err != nil {
			errs = append(errs, fmt.Errorf("market: %w", err))
		}
	}
	a.http.PruneCache()
	err := errors.Join(errs...)
	a.setStatus(func(s *Status) {
		s.Running = false
		s.Finished = time.Now()
		s.Progress = ""
		if err != nil {
			s.LastError = err.Error()
		}
	})
	return err
}

func (a *App) scrapeSource(ctx context.Context, src source.Source, opts ScrapeOptions) error {
	start := time.Now()
	runID, err := a.store.StartRun(ctx, src.Name(), start)
	if err != nil {
		return err
	}
	run := &store.Run{ID: runID, Source: src.Name(), StartedAt: start}
	defer func() {
		run.FinishedAt = time.Now()
		// Record the outcome even if ctx was cancelled.
		if err := a.store.FinishRun(context.WithoutCancel(ctx), run); err != nil {
			a.log.Error("record run", "err", err)
		}
	}()

	profiles := a.allProfiles()
	districts := config.ScrapeDistricts(a.cfg.Scrape.Districts, profiles)
	maxPages := opts.MaxPages
	if maxPages <= 0 {
		maxPages = a.cfg.Scrape.MaxPages
	}
	a.log.Info("scraping", "source", src.Name(), "districts", districts, "max_pages", maxPages)

	var candidates []*domain.Listing
	stats, err := src.Search(ctx, source.Query{Districts: districts, MaxPages: maxPages},
		func(page int, ls []domain.Listing) error {
			a.setStatus(func(s *Status) { s.Progress = fmt.Sprintf("%s: page %d", src.Label(), page) })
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
				if a.needsDetail(l, res, profiles) {
					cp := *l
					candidates = append(candidates, &cp)
				}
			}
			return nil
		})
	run.Pages, run.Found = stats.Pages, stats.Found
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
		run.Details, err = a.fetchDetails(ctx, src, candidates)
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
func (a *App) needsDetail(l *domain.Listing, res store.UpsertResult, profiles []*filter.Profile) bool {
	fresh := !l.DetailFetched.IsZero() && l.DetailFetched.Unix() > 0 &&
		time.Since(l.DetailFetched) < a.cfg.Scrape.DetailMaxAge.D()
	if fresh && !res.PriceChanged {
		return false
	}
	for _, p := range profiles {
		if p.Evaluate(l, nil).Pass {
			return true
		}
	}
	return false
}

func (a *App) fetchDetails(ctx context.Context, src source.Source, ls []*domain.Listing) (int, error) {
	limit := a.cfg.Scrape.DetailMaxPerRun
	if len(ls) > limit {
		a.log.Info("detail limit reached; remaining listings will be fetched next run",
			"source", src.Name(), "candidates", len(ls), "limit", limit)
		ls = ls[:limit]
	}
	n := 0
	for i, l := range ls {
		a.setStatus(func(s *Status) { s.Progress = fmt.Sprintf("%s: details %d/%d", src.Label(), i+1, len(ls)) })
		if err := src.Detail(ctx, l); err != nil {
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

func (a *App) dedup(ctx context.Context) error {
	ls, err := a.store.All(ctx, true)
	if err != nil {
		return err
	}
	groups := findDuplicates(ls)
	a.log.Info("dedup", "listings_in_groups", len(groups))
	return a.store.SetGroups(ctx, groups)
}

// RunScheduler scrapes periodically until ctx is cancelled. trigger requests
// an immediate run (e.g. from the web UI).
func (a *App) RunScheduler(ctx context.Context, trigger <-chan struct{}) {
	interval := a.cfg.Scrape.Interval.D()
	if a.cfg.Scrape.RunOnStart {
		a.runLogged(ctx)
	}
	var tick <-chan time.Time
	if interval > 0 {
		t := time.NewTicker(interval)
		defer t.Stop()
		tick = t.C
		a.log.Info("scheduler started", "interval", interval)
	} else {
		a.log.Info("scheduler disabled (interval 0); use 'scrape now' in the UI")
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick:
			a.runLogged(ctx)
		case <-trigger:
			a.runLogged(ctx)
		}
	}
}

func (a *App) runLogged(ctx context.Context) {
	if err := a.Scrape(ctx, ScrapeOptions{}); err != nil && !errors.Is(err, context.Canceled) {
		a.log.Error("scheduled scrape", "err", err)
	}
}
