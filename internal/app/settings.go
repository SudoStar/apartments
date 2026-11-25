package app

import (
	"context"
	"fmt"
	"maps"
	"time"

	"apartments/internal/config"
	"apartments/internal/filter"
	"apartments/internal/market"
)

// kvConfig holds a copy of the last configuration saved from the UI, used
// when the config file is missing.
const kvConfig = "config_yaml"

// effectiveConfig returns a copy of the current configuration whose
// profiles are the ones in effect (config file merged with the database).
func (a *App) effectiveConfig() *config.Config {
	cfg := a.Config().Clone()
	a.mu.RLock()
	cfg.Profiles = make(map[string]*filter.Profile, len(a.profiles))
	for name, p := range a.profiles {
		cp := *p
		cp.Hard.Districts = append([]int(nil), p.Hard.Districts...)
		cp.Soft.Keywords = append([]filter.KeywordPref(nil), p.Soft.Keywords...)
		cp.Soft.Transit.Lines = maps.Clone(p.Soft.Transit.Lines)
		cfg.Profiles[name] = &cp
	}
	a.mu.RUnlock()
	return cfg
}

// EditableConfig returns a deep copy of the configuration in effect, with
// all profiles, for editing and passing to UpdateConfig.
func (a *App) EditableConfig() *config.Config { return a.effectiveConfig() }

// UpdateConfig validates cfg, writes it to the config file and the
// database, and applies it. Scrape, market and profile settings take effect
// immediately (a running scrape finishes with its old settings); the
// returned list names changed settings that need a restart.
func (a *App) UpdateConfig(ctx context.Context, cfg *config.Config) (restart []string, err error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	ref := map[int]float64(nil)
	if cfg.ReferencePrices != a.Config().ReferencePrices {
		if ref, err = market.LoadReference(cfg.ReferencePrices); err != nil {
			return nil, fmt.Errorf("reference_prices: %w", err)
		}
	}
	srcs, err := buildSources(cfg, a.http)
	if err != nil {
		return nil, err
	}

	if a.cfgPath != "" {
		if err := config.Save(a.cfgPath, cfg); err != nil {
			return nil, fmt.Errorf("writing %s: %w", a.cfgPath, err)
		}
	}
	b, err := config.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	if err := a.store.SetKV(ctx, kvConfig, string(b)); err != nil {
		return nil, err
	}
	for name, p := range cfg.Profiles {
		y, err := config.MarshalProfile(p)
		if err != nil {
			return nil, err
		}
		if err := a.store.SaveProfile(ctx, name, y); err != nil {
			return nil, err
		}
	}
	stored, err := a.store.Profiles(ctx)
	if err != nil {
		return nil, err
	}
	for name := range stored {
		if _, ok := cfg.Profiles[name]; !ok {
			if err := a.store.DeleteProfile(ctx, name); err != nil {
				return nil, err
			}
		}
	}

	old := a.Config()
	a.mu.Lock()
	a.cfg = cfg
	a.sources = srcs
	if ref != nil || cfg.ReferencePrices == "" {
		a.ref = ref
	}
	a.cfgMod = time.Time{} // database and file now agree
	a.mu.Unlock()
	a.http.Update(cfg.Scrape.UserAgent, cfg.Scrape.MinDelay.D(), cfg.Scrape.CacheTTL.D())
	if err := a.loadProfiles(ctx); err != nil {
		return nil, err
	}
	if old.Market != cfg.Market || old.ReferencePrices != cfg.ReferencePrices {
		if err := a.RebuildMarket(ctx); err != nil {
			return nil, err
		}
	}
	select {
	case a.reschedule <- struct{}{}:
	default:
	}
	return a.RestartNeeded(), nil
}

// RestartNeeded lists settings that differ from the values the process was
// started with and only take effect after a restart.
func (a *App) RestartNeeded() []string {
	cur, boot := a.Config(), a.boot
	var out []string
	if cur.DB != boot.DB {
		out = append(out, "db")
	}
	if cur.Listen != boot.Listen {
		out = append(out, "listen")
	}
	if cur.CacheDir != boot.CacheDir {
		out = append(out, "cache_dir")
	}
	return out
}

// StoredConfig returns the configuration last saved from the UI, if any
// (used when the config file is missing).
func StoredConfig(ctx context.Context, st interface {
	GetKV(context.Context, string) (string, error)
}) (*config.Config, bool, error) {
	y, err := st.GetKV(ctx, kvConfig)
	if err != nil || y == "" {
		return nil, false, err
	}
	cfg, err := config.Parse([]byte(y))
	if err != nil {
		return nil, false, fmt.Errorf("stored configuration: %w", err)
	}
	return cfg, true, nil
}
