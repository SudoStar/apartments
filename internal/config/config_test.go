package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func load(t *testing.T, yml string) (*Config, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(p, []byte(yml), 0o644); err != nil {
		t.Fatal(err)
	}
	return Load(p)
}

func TestDurations(t *testing.T) {
	for in, want := range map[string]time.Duration{"0": 0, "0s": 0, "6h": 6 * time.Hour, "45m": 45 * time.Minute, `"2h30m"`: 150 * time.Minute} {
		c, err := load(t, "scrape:\n  interval: "+in+"\n")
		if err != nil {
			t.Errorf("interval %s: %v", in, err)
			continue
		}
		if c.Scrape.Interval.D() != want {
			t.Errorf("interval %s = %v, want %v", in, c.Scrape.Interval, want)
		}
	}
	for in, wantErr := range map[string]string{"6": "needs a unit", "soon": "invalid duration", "10m": "at least 30m"} {
		_, err := load(t, "scrape:\n  interval: "+in+"\n")
		if err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Errorf("interval %s: err = %v, want %q", in, err, wantErr)
		}
	}
}

func TestExampleConfigLoads(t *testing.T) {
	if _, err := Load("../../config.example.yaml"); err != nil {
		t.Fatal(err)
	}
}

func TestUnknownFieldRejected(t *testing.T) {
	if _, err := load(t, "scrape:\n  intervall: 1h\n"); err == nil {
		t.Error("typo in field name should be rejected")
	}
}

func TestSaveKeepsComments(t *testing.T) {
	src, err := os.ReadFile("../../config.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, src, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Scrape.Interval = Duration(12 * time.Hour)
	cfg.Scrape.Districts = []int{1050}
	cfg.Profiles["default"].Hard.PriceMax = 500000
	cfg.Profiles["default"].Soft.Transit.Weight = 2
	cfg.Profiles["default"].Soft.Keywords = cfg.Profiles["default"].Soft.Keywords[:1]
	delete(cfg.Profiles, "family")
	if err := Save(p, cfg); err != nil {
		t.Fatal(err)
	}
	out, _ := os.ReadFile(p)
	s := string(out)
	for _, want := range []string{
		"interval: 12h", "# how often `serve` re-scrapes", "price_max: 500000", "# Baurecht",
		"districts: [1050]", "transit:", "# 400k ideal", "price: {max: 400000",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("saved config lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "family") || strings.Contains(s, "label: quiet") {
		t.Errorf("removed entries still present:\n%s", s)
	}
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o600 {
		t.Errorf("mode changed to %v", st.Mode())
	}
	again, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if again.Scrape.Interval.D() != 12*time.Hour || again.Profiles["default"].Soft.Transit.Weight != 2 {
		t.Errorf("reload: %+v", again.Scrape)
	}
}

func TestDurationString(t *testing.T) {
	for d, want := range map[time.Duration]string{0: "0", 6 * time.Hour: "6h", 30 * time.Minute: "30m", 3 * time.Second: "3s", 90 * time.Minute: "1h30m", 168 * time.Hour: "168h"} {
		if got := Duration(d).String(); got != want {
			t.Errorf("%v → %q, want %q", d, got, want)
		}
	}
}
