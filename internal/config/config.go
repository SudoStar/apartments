// Package config loads the YAML configuration file.
package config

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"time"

	"apartments/internal/domain"
	"apartments/internal/filter"
	"apartments/internal/market"
)

// Config is the top-level configuration.
type Config struct {
	DB              string                     `yaml:"db"`
	Listen          string                     `yaml:"listen"`
	CacheDir        string                     `yaml:"cache_dir"`
	ReferencePrices string                     `yaml:"reference_prices"`
	Scrape          Scrape                     `yaml:"scrape"`
	Market          Market                     `yaml:"market"`
	Profiles        map[string]*filter.Profile `yaml:"profiles"`
}

// Scrape configures fetching.
type Scrape struct {
	Interval        Duration                `yaml:"interval"`
	RunOnStart      bool                    `yaml:"run_on_start"`
	UserAgent       string                  `yaml:"user_agent"`
	MinDelay        Duration                `yaml:"min_delay"`
	CacheTTL        Duration                `yaml:"cache_ttl"`
	MaxPages        int                     `yaml:"max_pages"`
	DetailMaxPerRun int                     `yaml:"detail_max_per_run"`
	DetailMaxAge    Duration                `yaml:"detail_max_age"`
	Geocode         bool                    `yaml:"geocode"`   // look up street addresses (data.wien.gv.at) for transit scoring
	Districts       []int                   `yaml:"districts"` // empty = union of all profiles' hard districts
	Sources         map[string]SourceConfig `yaml:"sources"`
}

// SourceConfig enables/disables a source.
type SourceConfig struct {
	Enabled bool `yaml:"enabled"`
}

// Market configures baseline computation.
type Market struct {
	WindowDays   int     `yaml:"window_days"`
	MinSample    int     `yaml:"min_sample"`
	ThresholdPct float64 `yaml:"threshold_pct"`
}

// MarketConfig converts to the market package's config.
func (m Market) MarketConfig() market.Config {
	return market.Config{
		Window:    time.Duration(m.WindowDays) * 24 * time.Hour,
		MinSample: m.MinSample,
		Threshold: m.ThresholdPct,
	}
}

// Default returns a configuration with defaults for every field.
func Default() *Config {
	return &Config{
		DB:              "apartments.db",
		Listen:          "127.0.0.1:8080",
		CacheDir:        "cache",
		ReferencePrices: "data/reference_prices.csv",
		Scrape: Scrape{
			Interval:        Duration(6 * time.Hour),
			RunOnStart:      false,
			UserAgent:       "Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0",
			MinDelay:        Duration(3 * time.Second),
			CacheTTL:        Duration(30 * time.Minute),
			MaxPages:        50,
			DetailMaxPerRun: 150,
			DetailMaxAge:    Duration(7 * 24 * time.Hour),
			Geocode:         true,
			Sources: map[string]SourceConfig{
				"willhaben":         {Enabled: true},
				"derstandard":       {Enabled: true},
				"immobilienscout24": {Enabled: true},
			},
		},
		Market:   Market{WindowDays: 90, MinSample: 8, ThresholdPct: 10},
		Profiles: map[string]*filter.Profile{},
	}
}

// Load reads path, applying defaults for missing values.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	cfg, err := Parse(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

// Validate checks the configuration.
func (c *Config) Validate() error {
	var errs []error
	if c.Scrape.MinDelay.D() < time.Second {
		errs = append(errs, errors.New("scrape.min_delay must be at least 1s (be polite)"))
	}
	if c.Scrape.Interval > 0 && c.Scrape.Interval.D() < 30*time.Minute {
		errs = append(errs, errors.New("scrape.interval must be at least 30m"))
	}
	if c.Scrape.MaxPages < 1 {
		errs = append(errs, errors.New("scrape.max_pages must be at least 1"))
	}
	if c.Scrape.DetailMaxPerRun < 0 {
		errs = append(errs, errors.New("scrape.detail_max_per_run must be ≥ 0"))
	}
	if c.Scrape.CacheTTL < 0 || c.Scrape.DetailMaxAge < 0 {
		errs = append(errs, errors.New("scrape durations must not be negative"))
	}
	for _, d := range c.Scrape.Districts {
		if _, ok := domain.DistrictByPostcode(d); !ok || d%10 != 0 {
			errs = append(errs, fmt.Errorf("scrape.districts: %d is not a Vienna district postcode (1010…1230)", d))
		}
	}
	if c.Market.WindowDays < 1 || c.Market.MinSample < 1 || c.Market.ThresholdPct < 0 {
		errs = append(errs, errors.New("market: window_days and min_sample must be ≥ 1, threshold_pct ≥ 0"))
	}
	if c.DB == "" || c.Listen == "" {
		errs = append(errs, errors.New("db and listen must not be empty"))
	}
	for name, p := range c.Profiles {
		if p == nil {
			errs = append(errs, fmt.Errorf("profile %q is empty", name))
			continue
		}
		p.Name = name
		if err := p.Validate(); err != nil {
			errs = append(errs, fmt.Errorf("profile %q: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

// ProfileNames returns profile names sorted, "default" first.
func (c *Config) ProfileNames() []string {
	names := make([]string, 0, len(c.Profiles))
	for n := range c.Profiles {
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

// ScrapeDistricts returns the districts to scrape: explicitly configured ones,
// else the union of all profiles' hard districts. Empty means all of Vienna.
func ScrapeDistricts(explicit []int, profiles []*filter.Profile) []int {
	if len(explicit) > 0 {
		return explicit
	}
	var out []int
	for _, p := range profiles {
		if len(p.Hard.Districts) == 0 {
			return nil // some profile wants all districts
		}
		for _, d := range p.Hard.Districts {
			if !slices.Contains(out, d) {
				out = append(out, d)
			}
		}
	}
	slices.Sort(out)
	return out
}
