package config

import (
	"fmt"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Duration is a time.Duration that decodes from YAML strings such as "6h",
// "3s" or "30m", and additionally accepts a bare 0 (meaning "disabled").
// Other bare numbers are rejected because their unit would be ambiguous.
type Duration time.Duration

// D returns the value as a time.Duration.
func (d Duration) D() time.Duration { return time.Duration(d) }

// String formats compactly: 6h, 30m, 3s, 1h30m, 0.
func (d Duration) String() string {
	if d == 0 {
		return "0"
	}
	s := time.Duration(d).String()
	if strings.HasSuffix(s, "m0s") {
		s = s[:len(s)-2]
	}
	if strings.HasSuffix(s, "h0m") {
		s = s[:len(s)-2]
	}
	return s
}

// MarshalYAML implements yaml.Marshaler.
func (d Duration) MarshalYAML() (any, error) {
	if d == 0 {
		return 0, nil
	}
	return d.String(), nil
}

// ParseDuration parses "6h", "30m", "0" etc. (as accepted in the config file).
func ParseDuration(s string) (Duration, error) {
	s = strings.TrimSpace(s)
	if s == "0" || s == "" {
		return 0, nil
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("invalid duration %q (use e.g. 6h, 30m, 3s, or 0)", s)
	}
	return Duration(v), nil
}

// UnmarshalYAML implements yaml.Unmarshaler.
func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.ScalarNode {
		return fmt.Errorf("line %d: expected a duration like 6h or 30m", n.Line)
	}
	if n.Tag == "!!int" || n.Tag == "!!float" {
		if n.Value == "0" || n.Value == "0.0" {
			*d = 0
			return nil
		}
		return fmt.Errorf("line %d: %q needs a unit, e.g. %sh, %sm or %ss", n.Line, n.Value, n.Value, n.Value, n.Value)
	}
	v, err := time.ParseDuration(n.Value)
	if err != nil {
		return fmt.Errorf("line %d: invalid duration %q (use e.g. 6h, 30m, 3s, or 0)", n.Line, n.Value)
	}
	*d = Duration(v)
	return nil
}
