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
