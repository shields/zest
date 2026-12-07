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
	"cmp"
	"errors"
	"fmt"
	"math"
	"path"
	"slices"
	"strconv"
	"strings"
)

// ErrPlan reports rules that cannot be applied to the devices present.
var ErrPlan = errors.New("settings do not fit the devices")

// Status is the outcome of comparing one desired value with what Zigbee2MQTT
// reports.
type Status string

// Comparison outcomes. Unreadable means the device's state never arrived, so
// nothing about it can be checked or confirmed.
const (
	StatusOK         Status = "ok"
	StatusDrift      Status = "drift"
	StatusMissing    Status = "missing"
	StatusUnreadable Status = "unreadable"
	StatusBlocked    Status = "blocked"
	StatusExtra      Status = "extra"
)

// defaultBindGroup is the id of the group Zigbee2MQTT keeps named
// default_bind_group.
const defaultBindGroup = 901

const (
	memberText     = "member"
	jsonEndpoint   = "endpoint"
	targetEndpoint = "endpoint"
)

// Setting is one desired value for a device, from the last rule that set it.
type Setting struct {
	Key      string
	Value    any
	Rule     string
	Step     float64
	Readable bool
}

// Target is everything the rules want for one device.
type Target struct {
	Device    Device
	Settings  []Setting
	Reporting []Desired
}

// Desired is one reporting entry for a device, from the last rule that set it.
type Desired struct {
	Reporting

	Rule string
}

// DesiredMember is one device endpoint that should be in a group. A member that
// cannot be written has a Blocked reason; an entry that matches no device has
// the entry's patterns for Name and no Address.
type DesiredMember struct {
	Group    string
	GroupID  int
	Name     string
	Address  string
	Endpoint int
	Blocked  string
}

type memberKey struct {
	group    string
	address  string
	endpoint int
}

func newMemberKey(group, address string, endpoint int) memberKey {
	return memberKey{group, strings.ToLower(address), endpoint}
}

// Plan is everything the rules and groups want of the devices present.
type Plan struct {
	Targets []Target
	Members []DesiredMember

	only     string
	groups   []string
	declared map[memberKey]bool
	inv      Inventory
}

// Item is one comparison in a check. Others names the devices besides Device
// that a write reaches.
type Item struct {
	Device  string
	Address string
	Key     string
	Desired string
	Actual  string
	Rule    string
	Status  Status
	Others  []string

	Setting   *Setting
	Reporting *Desired
	Member    *DesiredMember
}

type kind int

const (
	kindExtra kind = iota
	kindSetting
	kindReporting
	kindMember
)

// kind says what a write of the item would be; an item with nothing to write
// is an extra.
func (it *Item) kind() kind {
	switch {
	case it.Setting != nil:
		return kindSetting
	case it.Reporting != nil:
		return kindReporting
	case it.Member != nil:
		return kindMember
	default:
		return kindExtra
	}
}

// Resolve matches rules to devices and validates every desired value against
// what the device exposes. Devices a pattern matched but that cannot be
// configured are skipped with a note; naming one explicitly is an error. A
// device Zigbee2MQTT does not support still gets its reporting, but not its
// settings, which would be checked against a definition that Zigbee2MQTT
// generated; such a device counts as matched by a rule only if the rule has
// reporting. Only, if not empty, narrows the result to devices whose name
// matches it, and is an error if that leaves none. A group the file declares
// must exist; a member entry that matches no device, or names one that cannot
// join, is blocked rather than an error, and a pattern that matches such a
// device skips it with a note.
func Resolve(c *Config, inv Inventory, only string) (Plan, []string, error) {
	if _, err := path.Match(only, ""); err != nil {
		return Plan{}, nil, fmt.Errorf("%w: bad device pattern %q", ErrPlan, only)
	}
	var notes, problems []string
	reserved := c.reservedKeys()
	byAddress := map[string]*Target{}
	for i, r := range c.Rules {
		label := ruleLabel(i, r)
		matched := 0
		for _, d := range inv.Devices {
			if !r.matches(&d) {
				continue
			}
			if why := unusable(&d); why != "" {
				if r.names(d.Name) {
					problems = append(problems, fmt.Sprintf("%s: %s is %s", label, d.Name, why))
				} else {
					notes = append(notes, fmt.Sprintf("%s: skipped %s, which is %s", label, d.Name, why))
				}
				continue
			}
			rule := r
			if why := unsettable(&d); why != "" && len(r.Settings) > 0 {
				if r.names(d.Name) {
					problems = append(problems, fmt.Sprintf("%s: %s is %s", label, d.Name, why))
					continue
				}
				rule.Settings = nil
				if len(r.Reporting) == 0 {
					notes = append(notes, fmt.Sprintf("%s: skipped %s, which is %s", label, d.Name, why))
					continue
				}
				notes = append(notes, fmt.Sprintf("%s: skipped settings of %s, which is %s", label, d.Name, why))
			}
			matched++
			if only != "" && !globMatch(only, d.Name) {
				continue
			}
			t := byAddress[d.Address]
			if t == nil {
				t = &Target{Device: d}
				byAddress[d.Address] = t
			}
			problems = append(problems, t.add(label, rule, reserved)...)
		}
		if matched == 0 {
			problems = append(problems, label+": matches no device")
		}
	}
	plan := Plan{only: only, declared: map[memberKey]bool{}, inv: inv}
	groupNotes, groupProblems := plan.addMembers(c.Groups)
	notes = append(notes, groupNotes...)
	problems = append(problems, groupProblems...)
	if only != "" && len(byAddress) == 0 && len(plan.Members) == 0 {
		problems = append(problems, fmt.Sprintf("-device %q matches none of the devices the rules select", only))
	}
	if len(problems) > 0 {
		return Plan{}, notes, fmt.Errorf("%w:\n  %s", ErrPlan, strings.Join(problems, "\n  "))
	}
	plan.Targets = make([]Target, 0, len(byAddress))
	for _, t := range byAddress {
		plan.Targets = append(plan.Targets, *t)
	}
	slices.SortFunc(plan.Targets, func(a, b Target) int { return cmp.Compare(a.Device.Name, b.Device.Name) })
	slices.SortFunc(plan.Members, func(a, b DesiredMember) int {
		return cmp.Or(cmp.Compare(a.Group, b.Group), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Endpoint, b.Endpoint),
			cmp.Compare(a.Address, b.Address))
	})
	return plan, notes, nil
}

// addMembers resolves the declared groups' members into the plan. A member
// that passes the device filter is added; every one that could join is also
// recorded as declared, so that the filter does not make it look undeclared.
// An entry that names a device exactly is added even where a pattern of an
// earlier entry skipped the same device and endpoint.
func (p *Plan) addMembers(groups []GroupDecl) (notes, problems []string) {
	added := map[memberKey]bool{}
	note := func(text string) {
		if !slices.Contains(notes, text) {
			notes = append(notes, text)
		}
	}
	for _, g := range groups {
		i := slices.IndexFunc(p.inv.Groups, func(o Group) bool { return o.Name == g.Name })
		if i < 0 {
			problems = append(problems, fmt.Sprintf("group %s: Zigbee2MQTT has no such group", g.Name))
			continue
		}
		p.groups = append(p.groups, g.Name)
		label := "group " + g.Name
		for _, m := range g.Members {
			matched := false
			for _, d := range p.inv.Devices {
				if !slices.ContainsFunc(m.Name, func(pattern string) bool { return globMatch(pattern, d.Name) }) {
					continue
				}
				matched = true
				why := unusable(&d)
				if _, ok := d.Endpoints[strconv.Itoa(m.Endpoint)]; why == "" && !ok {
					why = fmt.Sprintf("has no endpoint %d", m.Endpoint)
				} else if why != "" {
					why = "is " + why
				}
				key := newMemberKey(g.Name, d.Address, m.Endpoint)
				if why != "" && !slices.Contains(m.Name, d.Name) {
					if d.Power == "Battery" && inactive(&d) == "" {
						p.declared[key] = true
					}
					note(fmt.Sprintf("%s: skipped %s, which %s", label, d.Name, why))
					continue
				}
				want := DesiredMember{
					Group: g.Name, GroupID: p.inv.Groups[i].ID, Name: d.Name, Address: d.Address,
					Endpoint: m.Endpoint,
				}
				if why != "" {
					want.Blocked = "device " + why
				}
				p.declared[key] = true
				if added[key] {
					continue
				}
				added[key] = true
				if p.only == "" || globMatch(p.only, d.Name) {
					p.Members = append(p.Members, want)
				}
			}
			if !matched && p.only == "" {
				p.Members = append(p.Members, DesiredMember{
					Group: g.Name, GroupID: p.inv.Groups[i].ID, Name: strings.Join(m.Name, ", "),
					Endpoint: m.Endpoint, Blocked: "matches no device",
				})
			}
		}
	}
	return notes, problems
}

func ruleLabel(i int, r Rule) string {
	if r.Name != "" {
		return r.Name
	}
	return "rule " + strconv.Itoa(i+1)
}

func (r *Rule) matches(d *Device) bool {
	if len(r.Match.Model) > 0 && (d.Definition == nil || !slices.Contains(r.Match.Model, d.Definition.Model)) {
		return false
	}
	if len(r.Match.Name) > 0 && !slices.ContainsFunc(r.Match.Name, func(p string) bool { return globMatch(p, d.Name) }) {
		return false
	}
	return !slices.ContainsFunc(r.Exclude, func(p string) bool { return globMatch(p, d.Name) })
}

func (r *Rule) names(name string) bool {
	return slices.Contains(r.Match.Name, name)
}

func globMatch(pattern, name string) bool {
	ok, err := path.Match(pattern, name)
	return err == nil && ok
}

func unusable(d *Device) string {
	if why := inactive(d); why != "" {
		return why
	}
	if d.Power == "Battery" {
		return "battery powered"
	}
	return ""
}

// inactive says why a device is not one that Zigbee2MQTT can be asked to do
// anything with.
func inactive(d *Device) string {
	switch {
	case d.Type == "Coordinator":
		return "the coordinator"
	case d.Disabled:
		return "disabled"
	case d.InterviewState != "SUCCESSFUL":
		return "not interviewed"
	default:
		return ""
	}
}

// unsettable says why a device that is otherwise usable cannot have settings:
// Zigbee2MQTT generated its definition, or published none, so its exposes need
// not match the device.
func unsettable(d *Device) string {
	if d.Definition == nil || !d.Supported {
		return "not supported by Zigbee2MQTT"
	}
	return ""
}

func (t *Target) add(label string, r Rule, reserved List) []string {
	var problems []string
	props := t.Device.properties()
	for _, key := range sortedKeys(r.Settings) {
		value := r.Settings[key]
		e, why := validate(props, reserved, key, value)
		if why != "" {
			problems = append(problems, fmt.Sprintf("%s: %s: %s", label, t.Device.Name, why))
			continue
		}
		s := Setting{Key: key, Value: value, Rule: label, Readable: e.Access&accessGet != 0}
		if e.Step != nil {
			s.Step = *e.Step
		}
		if i := slices.IndexFunc(t.Settings, func(o Setting) bool { return o.Key == key }); i >= 0 {
			t.Settings[i] = s
		} else {
			t.Settings = append(t.Settings, s)
		}
	}
	for _, rep := range r.Reporting {
		if why := t.Device.supports(rep); why != "" {
			problems = append(problems, fmt.Sprintf("%s: %s: %s", label, t.Device.Name, why))
			continue
		}
		d := Desired{Reporting: rep, Rule: label}
		if i := slices.IndexFunc(t.Reporting, func(o Desired) bool { return o.sameAttribute(rep) }); i >= 0 {
			t.Reporting[i] = d
		} else {
			t.Reporting = append(t.Reporting, d)
		}
	}
	return problems
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func (r Reporting) sameAttribute(o Reporting) bool {
	return r.Endpoint == o.Endpoint && r.Cluster == o.Cluster && r.Attribute == o.Attribute
}

// validate checks a desired value against the expose Zigbee2MQTT publishes
// for it, since Zigbee2MQTT passes /set values to the device unchecked.
func validate(props map[string]Expose, reserved List, key string, value any) (Expose, string) {
	e, ok := props[key]
	switch {
	case !ok:
		return e, key + " is not exposed"
	case slices.Contains(reserved, e.Name) || slices.Contains(reserved, key):
		return e, key + " is reserved"
	case e.Access&(accessState|accessSet) != accessState|accessSet:
		return e, key + " is not both published and settable"
	}
	switch e.Type {
	case "numeric":
		return e, validateNumber(e, key, value)
	case "enum":
		if !slices.ContainsFunc(e.Values, func(v any) bool { return equal(v, value, 0) }) {
			return e, fmt.Sprintf("%s must be one of %s", key, formatList(e.Values))
		}
	case "binary":
		if !equal(e.On, value, 0) && !equal(e.Off, value, 0) {
			return e, fmt.Sprintf("%s must be %s or %s", key, quote(e.On), quote(e.Off))
		}
	default:
		return e, fmt.Sprintf("%s is a %s, which zest does not set", key, e.Type)
	}
	return e, ""
}

func validateNumber(e Expose, key string, value any) string {
	n, ok := number(value)
	if !ok {
		return key + " must be a number"
	}
	if slices.ContainsFunc(e.Presets, func(p Preset) bool { return equal(p.Value, value, 0) }) {
		return ""
	}
	if (e.Min != nil && n < *e.Min) || (e.Max != nil && n > *e.Max) {
		return fmt.Sprintf("%s must be within %s to %s", key, bound(e.Min), bound(e.Max))
	}
	if e.Step != nil && *e.Step > 0 {
		base := 0.0
		if e.Min != nil {
			base = *e.Min
		}
		steps := (n - base) / *e.Step
		if math.Abs(steps-math.Round(steps)) > 1e-9 {
			return fmt.Sprintf("%s must be a multiple of %s", key, format(*e.Step))
		}
	}
	return ""
}

func bound(p *float64) string {
	if p == nil {
		return "any"
	}
	return format(*p)
}

func formatList(values []any) string {
	out := make([]string, len(values))
	for i, v := range values {
		out[i] = quote(v)
	}
	return strings.Join(out, ", ")
}

func quote(v any) string {
	if s, ok := v.(string); ok {
		return strconv.Quote(s)
	}
	return format(v)
}

func number(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case float64:
		return n, true
	default:
		return 0, false
	}
}

// equal compares a YAML value with a JSON value: numbers by value, within half
// of the expose's step if it has one, and everything else exactly.
func equal(a, b any, step float64) bool {
	x, ok1 := number(a)
	y, ok2 := number(b)
	if ok1 || ok2 {
		return ok1 && ok2 && math.Abs(x-y) <= step/2
	}
	return a == b
}

func (d *Device) supports(r Reporting) string {
	ep, ok := d.Endpoints[strconv.Itoa(r.Endpoint)]
	if !ok {
		return fmt.Sprintf("has no endpoint %d", r.Endpoint)
	}
	if !slices.Contains(ep.Clusters.Input, r.Cluster) {
		return fmt.Sprintf("endpoint %d has no %s server cluster", r.Endpoint, r.Cluster)
	}
	return ""
}

// Compare reports every desired value against Zigbee2MQTT's cached state and
// reporting. States are keyed by friendly name; a device without one is
// unreadable. Reporting matches only while its cluster is bound to the
// coordinator, whose address is given, since a report goes only where the
// device's binding table sends it. Members are compared with the groups
// Zigbee2MQTT lists. If the file declares groups, every group, and every member
// of one, that it does not declare is reported as extra.
func Compare(p Plan, coordinator string, states map[string]map[string]any) []Item {
	var items []Item
	for _, t := range p.Targets {
		state, readable := states[t.Device.Name]
		for i := range t.Settings {
			s := &t.Settings[i]
			item := Item{
				Device: t.Device.Name, Address: t.Device.Address, Key: s.Key, Desired: format(s.Value),
				Rule: s.Rule, Setting: s, Actual: "-",
			}
			actual, ok := state[s.Key]
			switch {
			case !readable:
				item.Status = StatusUnreadable
			case !ok:
				item.Status = StatusMissing
			case equal(s.Value, actual, s.Step):
				item.Status, item.Actual = StatusOK, format(actual)
			default:
				item.Status, item.Actual = StatusDrift, format(actual)
			}
			items = append(items, item)
		}
		for i := range t.Reporting {
			items = append(items, t.Device.compareReporting(&t.Reporting[i], coordinator))
		}
	}
	for i := range p.Members {
		items = append(items, p.compareMember(&p.Members[i]))
	}
	return append(items, p.extras()...)
}

func (p *Plan) compareMember(m *DesiredMember) Item {
	item := Item{
		Device: m.Name, Address: m.Address, Key: memberLabel(m.Group, m.Endpoint), Desired: memberText,
		Rule: "group " + m.Group, Member: m, Actual: "-",
	}
	switch i := slices.IndexFunc(p.inv.Groups, func(g Group) bool { return g.Name == m.Group }); {
	case m.Blocked != "":
		item.Status, item.Actual = StatusBlocked, m.Blocked
	case i >= 0 && p.inv.Groups[i].has(m.Address, m.Endpoint):
		item.Status, item.Actual = StatusOK, memberText
	default:
		item.Status = StatusMissing
	}
	return item
}

func memberLabel(group string, endpoint int) string {
	return fmt.Sprintf("member %d of %s", endpoint, group)
}

// extras lists what Zigbee2MQTT has that a file with groups does not declare.
// Devices that cannot be asked to do anything are left out, and so are the
// group rows when -device selects a device, since a group is none.
func (p *Plan) extras() []Item {
	if len(p.groups) == 0 {
		return nil
	}
	var items []Item
	for _, g := range p.inv.Groups {
		if p.only == "" && g.ID != defaultBindGroup && !slices.Contains(p.groups, g.Name) {
			items = append(items, Item{
				Device: g.Name, Key: "group", Desired: "-", Actual: fmt.Sprintf("%d members", len(g.Members)),
				Status: StatusExtra,
			})
		}
		for _, m := range g.Members {
			name := m.Address
			isMember := func(d Device) bool { return strings.EqualFold(d.Address, m.Address) }
			if i := slices.IndexFunc(p.inv.Devices, isMember); i >= 0 {
				if inactive(&p.inv.Devices[i]) != "" {
					continue
				}
				name = p.inv.Devices[i].Name
			}
			if p.declared[newMemberKey(g.Name, m.Address, m.Endpoint)] || (p.only != "" && !globMatch(p.only, name)) {
				continue
			}
			items = append(items, Item{
				Device: name, Address: m.Address, Key: memberLabel(g.Name, m.Endpoint), Desired: "-", Actual: memberText,
				Status: StatusExtra,
			})
		}
	}
	slices.SortFunc(items, func(a, b Item) int {
		return cmp.Or(cmp.Compare(a.Device, b.Device), cmp.Compare(a.Key, b.Key))
	})
	return items
}

func (d *Device) compareReporting(r *Desired, coordinator string) Item {
	item := Item{
		Device: d.Name, Address: d.Address, Key: r.key(), Desired: r.describe(), Rule: r.Rule, Reporting: r,
		Status: StatusMissing, Actual: "-",
	}
	ep := d.Endpoints[strconv.Itoa(r.Endpoint)]
	for _, seen := range ep.Reporting {
		if seen.Cluster != r.Cluster || format(seen.Attribute) != r.Attribute {
			continue
		}
		item.Actual = seen.describe()
		item.Status = StatusDrift
		if seen.Min == r.Min && seen.Max == r.Max && (r.Change == nil || equal(*r.Change, seen.Change, 0)) {
			item.Status = StatusOK
		}
	}
	bound := slices.ContainsFunc(ep.Bindings, func(b Binding) bool {
		return coordinator != "" && b.Cluster == r.Cluster && b.Target.Type == targetEndpoint &&
			strings.EqualFold(b.Target.Address, coordinator)
	})
	if item.Status != StatusMissing && !bound {
		item.Actual += ", not bound to the coordinator"
		item.Status = StatusDrift
	}
	return item
}

func (r Reporting) key() string {
	return fmt.Sprintf("reporting %d/%s.%s", r.Endpoint, r.Cluster, r.Attribute)
}

func (r Reporting) describe() string {
	s := fmt.Sprintf("min %d max %d", r.Min, r.Max)
	if r.Change != nil {
		s += " change " + format(*r.Change)
	}
	return s
}

func (r ReportingSeen) describe() string {
	s := fmt.Sprintf("min %d max %d", r.Min, r.Max)
	if r.Change != nil {
		s += " change " + format(r.Change)
	}
	return s
}

func format(v any) string {
	if n, ok := number(v); ok {
		return strconv.FormatFloat(n, 'f', -1, 64)
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}
