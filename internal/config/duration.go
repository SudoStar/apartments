package config

import (
	"fmt"
	"time"

	"gopkg.in/yaml.v3"
)

// Duration is a time.Duration that decodes from YAML strings such as "6h",
// "3s" or "30m", and additionally accepts a bare 0 (meaning "disabled").
// Other bare numbers are rejected because their unit would be ambiguous.
type Duration time.Duration

// D returns the value as a time.Duration.
func (d Duration) D() time.Duration { return time.Duration(d) }

func (d Duration) String() string { return time.Duration(d).String() }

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
