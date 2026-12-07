// Copyright © 2026 Michael Shields
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package zest

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"path"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// ErrConfig reports a settings file that cannot be used.
var ErrConfig = errors.New("invalid settings file")

const maxReportInterval = 65535

// Zigbee2MQTT looks an attribute given as a string up by name only, so a number
// would never be found.
var attributeName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$`)

var defaultReserved = List{"brightness", "color", "color_mode", "color_temp", "effect", "state", "transition"}

// Config is the desired state: rules applied in order, the later rule winning
// for the same device and key, and the members of groups. Reserved names more
// keys that no rule may set, such as a value a home controller changes as
// conditions change, which a fixed value would fight. The keys in
// defaultReserved, of live state and of a single command, are always reserved.
type Config struct {
	Reserved List        `yaml:"reserved"`
	Groups   []GroupDecl `yaml:"groups"`
	Rules    []Rule      `yaml:"rules"`
}

// GroupDecl is a Zigbee2MQTT group, which must already exist, and the device
// endpoints that should be its members.
type GroupDecl struct {
	Name    string       `yaml:"name"`
	Members []MemberDecl `yaml:"members"`
}

// MemberDecl selects the devices whose friendly name matches a pattern in Name,
// and the endpoint of each that joins the group.
type MemberDecl struct {
	Name     List `yaml:"name"`
	Endpoint int  `yaml:"endpoint"`
}

// Rule selects devices and gives the settings and reporting they should have.
type Rule struct {
	Name      string         `yaml:"name"`
	Match     Match          `yaml:"match"`
	Exclude   List           `yaml:"exclude"`
	Settings  map[string]any `yaml:"settings"`
	Reporting []Reporting    `yaml:"reporting"`
}

// Match selects devices whose model is in Model and whose friendly name
// matches a pattern in Name; an empty field matches every device.
type Match struct {
	Model List `yaml:"model"`
	Name  List `yaml:"name"`
}

// Reporting is one attribute's ZCL reporting configuration, in the raw units
// the device uses. A nil Change leaves the reportable change unset, as for a
// discrete attribute.
type Reporting struct {
	Endpoint  int      `yaml:"endpoint"`
	Cluster   string   `yaml:"cluster"`
	Attribute string   `yaml:"attribute"`
	Min       int      `yaml:"min"`
	Max       int      `yaml:"max"`
	Change    *float64 `yaml:"change"`
}

// List accepts a single string or a sequence of strings.
type List []string

// UnmarshalYAML implements yaml.Unmarshaler.
func (l *List) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		n = &yaml.Node{Kind: yaml.SequenceNode, Content: []*yaml.Node{n}}
	}
	var s []string
	if err := n.Decode(&s); err != nil {
		return err
	}
	*l = s
	return nil
}

// Load parses and lints a settings file.
func Load(r io.Reader) (*Config, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var c Config
	switch err = dec.Decode(&c); {
	case errors.Is(err, io.EOF):
		return nil, fmt.Errorf("%w: empty file", ErrConfig)
	case err != nil:
		return nil, fmt.Errorf("%w: %w", ErrConfig, err)
	}
	var next yaml.Node
	switch err = dec.Decode(&next); {
	case err == nil:
		return nil, fmt.Errorf("%w: more than one YAML document", ErrConfig)
	case !errors.Is(err, io.EOF):
		return nil, fmt.Errorf("%w: %w", ErrConfig, err)
	}
	if err = c.lint(); err != nil {
		return nil, err
	}
	return &c, nil
}

func (c *Config) reservedKeys() List {
	return slices.Concat(defaultReserved, c.Reserved)
}

func (c *Config) lint() error {
	if len(c.Rules) == 0 && len(c.Groups) == 0 {
		return fmt.Errorf("%w: no rules or groups", ErrConfig)
	}
	reserved := c.reservedKeys()
	var problems []string
	for _, key := range reserved {
		if key == "" {
			problems = append(problems, "reserved: empty key")
		}
	}
	for i, r := range c.Rules {
		label := fmt.Sprintf("rule %d", i+1)
		if r.Name != "" {
			label += fmt.Sprintf(" (%s)", r.Name)
		}
		for _, p := range r.problems(reserved) {
			problems = append(problems, label+": "+p)
		}
	}
	problems = append(problems, c.groupProblems()...)
	if len(problems) > 0 {
		return fmt.Errorf("%w:\n  %s", ErrConfig, strings.Join(problems, "\n  "))
	}
	return nil
}

// needsGroups reports whether checking the file needs bridge/groups.
func (c *Config) needsGroups() bool {
	return len(c.Groups) > 0
}

func (c *Config) groupProblems() []string {
	var out []string
	seen := map[string]bool{}
	for i, g := range c.Groups {
		label := fmt.Sprintf("group %d", i+1)
		switch {
		case g.Name == "":
			out = append(out, label+": empty name")
		case seen[g.Name]:
			out = append(out, fmt.Sprintf("%s: %s is declared twice", label, g.Name))
		default:
		}
		seen[g.Name] = true
		if g.Name != "" {
			label += fmt.Sprintf(" (%s)", g.Name)
		}
		for _, m := range g.Members {
			out = append(out, m.problems(label)...)
		}
	}
	return out
}

func (m MemberDecl) problems(label string) []string {
	var out []string
	if len(m.Name) == 0 {
		out = append(out, label+": a member needs a name")
	}
	for _, pattern := range m.Name {
		if _, err := path.Match(pattern, ""); err != nil {
			out = append(out, fmt.Sprintf("%s: bad name pattern %q", label, pattern))
		}
	}
	if m.Endpoint < 1 || m.Endpoint > 240 {
		out = append(out, fmt.Sprintf("%s: member %s: endpoint must be 1 to 240", label, strings.Join(m.Name, ", ")))
	}
	return out
}

func (r *Rule) problems(reserved List) []string {
	var out []string
	if len(r.Match.Model) == 0 && len(r.Match.Name) == 0 {
		out = append(out, "match needs a model or a name")
	}
	for _, pattern := range append(append(List{}, r.Match.Name...), r.Exclude...) {
		if _, err := path.Match(pattern, ""); err != nil {
			out = append(out, fmt.Sprintf("bad name pattern %q", pattern))
		}
	}
	if len(r.Settings) == 0 && len(r.Reporting) == 0 {
		out = append(out, "no settings or reporting")
	}
	for _, key := range sortedKeys(r.Settings) {
		value := r.Settings[key]
		if slices.Contains(reserved, key) {
			out = append(out, fmt.Sprintf("setting %s is reserved", key))
		}
		switch v := value.(type) {
		case string, int, bool:
		case float64:
			if math.IsNaN(v) || math.IsInf(v, 0) {
				out = append(out, fmt.Sprintf("setting %s must be finite", key))
			}
		default:
			out = append(out, fmt.Sprintf("setting %s must be a string, number or boolean", key))
		}
	}
	for _, rep := range r.Reporting {
		out = append(out, rep.problems()...)
	}
	return out
}

func (r Reporting) problems() []string {
	var out []string
	name := r.Cluster + "." + r.Attribute
	if r.Endpoint < 1 || r.Endpoint > 240 {
		out = append(out, fmt.Sprintf("reporting %s: endpoint must be 1 to 240", name))
	}
	if r.Cluster == "" || r.Attribute == "" {
		out = append(out, "reporting needs a cluster and an attribute")
	} else if !attributeName.MatchString(r.Attribute) {
		out = append(out, fmt.Sprintf("reporting %s: the attribute must be a ZCL attribute name", name))
	}
	// A maximum of 0xffff turns reporting off, and Zigbee2MQTT then drops the
	// entry, so it could never be seen to match.
	if r.Min < 0 || r.Max < 0 || r.Min >= maxReportInterval || r.Max >= maxReportInterval {
		out = append(out, fmt.Sprintf("reporting %s: intervals must be 0 to %d seconds", name, maxReportInterval-1))
	}
	if r.Max != 0 && r.Min > r.Max {
		out = append(out, fmt.Sprintf("reporting %s: min is above max", name))
	}
	if r.Change != nil && (!(*r.Change >= 0) || math.IsInf(*r.Change, 0)) {
		out = append(out, fmt.Sprintf("reporting %s: change must be finite and not negative", name))
	}
	return out
}
