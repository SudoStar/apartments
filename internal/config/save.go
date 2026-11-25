package config

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"

	"apartments/internal/filter"
)

// Marshal renders cfg as YAML.
func Marshal(cfg *Config) ([]byte, error) {
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(cfg); err != nil {
		return nil, err
	}
	return b.Bytes(), enc.Close()
}

// Parse decodes and validates YAML produced by Marshal (or written by hand),
// applying defaults for missing values.
func Parse(b []byte) (*Config, error) {
	cfg := Default()
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(cfg); err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// Clone returns a deep copy of cfg.
func (c *Config) Clone() *Config {
	b, err := Marshal(c)
	if err != nil {
		panic("config: clone: " + err.Error())
	}
	out := Default()
	if err := yaml.Unmarshal(b, out); err != nil {
		panic("config: clone: " + err.Error())
	}
	for name, p := range out.Profiles {
		if p != nil {
			p.Name = name
		}
	}
	return out
}

// Save writes cfg to path atomically. When the file already exists, its
// comments, key order and flow style are kept: values are updated in place,
// new keys are appended and keys no longer present are removed.
func Save(path string, cfg *Config) error {
	var fresh yaml.Node
	if err := fresh.Encode(cfg); err != nil {
		return err
	}
	doc := &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{&fresh}}
	if old, err := os.ReadFile(path); err == nil {
		var existing yaml.Node
		if err := yaml.Unmarshal(old, &existing); err == nil && existing.Kind == yaml.DocumentNode &&
			len(existing.Content) == 1 && existing.Content[0].Kind == yaml.MappingNode {
			merge(existing.Content[0], &fresh)
			doc = &existing
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return err
	}
	if err := enc.Close(); err != nil {
		return err
	}
	// Never write something that wouldn't load again.
	if _, err := Parse(b.Bytes()); err != nil {
		return fmt.Errorf("refusing to write invalid config: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".config-*.yaml")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b.Bytes()); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	mode := fs.FileMode(0o644)
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
	}
	os.Chmod(tmp.Name(), mode)
	return os.Rename(tmp.Name(), path)
}

// merge updates dst in place with the values of src, keeping dst's comments
// and styles.
func merge(dst, src *yaml.Node) {
	switch {
	case dst.Kind == yaml.MappingNode && src.Kind == yaml.MappingNode:
		var out []*yaml.Node
		inDst := map[string]bool{}
		for i := 0; i+1 < len(dst.Content); i += 2 {
			k, v := dst.Content[i], dst.Content[i+1]
			sv := lookup(src, k.Value)
			if sv == nil {
				continue // removed
			}
			inDst[k.Value] = true
			merge(v, sv)
			out = append(out, k, v)
		}
		for i := 0; i+1 < len(src.Content); i += 2 {
			if !inDst[src.Content[i].Value] {
				out = append(out, src.Content[i], src.Content[i+1])
			}
		}
		dst.Content = out
	case dst.Kind == yaml.SequenceNode && src.Kind == yaml.SequenceNode:
		if len(dst.Content) == len(src.Content) {
			for i := range dst.Content {
				merge(dst.Content[i], src.Content[i])
			}
			return
		}
		var itemStyle yaml.Style
		if len(dst.Content) > 0 {
			itemStyle = dst.Content[0].Style
		}
		for _, n := range src.Content {
			if n.Kind != yaml.ScalarNode {
				n.Style = itemStyle
			}
		}
		dst.Content = src.Content
	case dst.Kind == yaml.ScalarNode && src.Kind == yaml.ScalarNode:
		if dst.Value != src.Value || dst.Tag != src.Tag {
			dst.Value, dst.Tag, dst.Style = src.Value, src.Tag, src.Style
		}
	default:
		hc, lc, fc := dst.HeadComment, dst.LineComment, dst.FootComment
		style := dst.Style &^ (yaml.DoubleQuotedStyle | yaml.SingleQuotedStyle | yaml.LiteralStyle | yaml.FoldedStyle)
		*dst = *src
		dst.HeadComment, dst.LineComment, dst.FootComment = hc, lc, fc
		if dst.Kind != yaml.ScalarNode {
			dst.Style = style
		}
	}
}

func lookup(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// MarshalProfile renders one profile as YAML (as stored in the database).
func MarshalProfile(p *filter.Profile) (string, error) {
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(p); err != nil {
		return "", err
	}
	return b.String(), enc.Close()
}
