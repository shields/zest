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
	"maps"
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

// DesiredBind is the clusters of one source endpoint that should be bound to
// one target, from the last rule that declared the pair. The target is a group
// (Group and GroupID) or an endpoint of another device (TargetAddress and
// TargetEndpoint, with no address if no device has the name). Target names it
// as a binding of the inventory does. A bind that cannot be written has a
// Blocked reason. Others names the devices besides the source that a write
// reaches.
type DesiredBind struct {
	Source         string
	Address        string
	Endpoint       int
	Group          string
	GroupID        int
	TargetAddress  string
	TargetEndpoint int
	Target         string
	Key            string
	Clusters       []string
	Rule           string
	Blocked        string
	Others         []string
}

type bindKey struct {
	address  string
	endpoint string
	target   string
}

func (b *DesiredBind) key() bindKey {
	return bindKey{strings.ToLower(b.Address), strconv.Itoa(b.Endpoint), b.Target}
}

// Plan is everything the rules and groups want of the devices present.
type Plan struct {
	Targets []Target
	Members []DesiredMember
	Binds   []DesiredBind

	only          string
	groups        []string
	declared      map[memberKey]bool
	declaredBinds map[bindKey][]string
	hasBinds      bool
	inv           Inventory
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
	Target  string
	Others  []string

	Setting   *Setting
	Reporting *Desired
	Member    *DesiredMember
	Bind      *DesiredBind

	// Unbound is the clusters of a bind that Zigbee2MQTT has not recorded.
	Unbound []string
}

type kind int

const (
	kindExtra kind = iota
	kindSetting
	kindReporting
	kindMember
	kindBind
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
	case it.Bind != nil:
		return kindBind
	default:
		return kindExtra
	}
}

// done says whether the item needs no write. With resend, an ok item is
// written again, since zest compares it with what Zigbee2MQTT recorded or last
// published, which a device reset in place leaves behind; a bind to a blocked
// target is not, as it would only fail.
func (it *Item) done(resend bool) bool {
	return it.Status == StatusOK && (!resend || it.Bind != nil && it.Bind.Blocked != "")
}

// Resolve matches rules to devices and validates every desired value against
// what the device exposes. Devices a pattern matched but that cannot be
// configured are skipped with a note; naming one explicitly is an error. A
// device Zigbee2MQTT does not support still gets its reporting and bindings,
// but not its settings, which would be checked against a definition that
// Zigbee2MQTT generated, and a battery powered one gets only its bindings; such
// a device counts as matched by a rule only if something of the rule is left
// for it. Only, if not empty, narrows the result to devices whose name matches
// it, and is an error if that leaves none. A group the file declares must
// exist; a member entry that matches no device, or names one that cannot join,
// is blocked rather than an error, and a pattern that matches such a device
// skips it with a note. A binding is a problem only for a device that Only
// selects: its source needs the endpoint and the clusters, and its target group
// must exist, while a target device that is absent or cannot take the clusters
// only blocks it.
func Resolve(c *Config, inv Inventory, only string) (Plan, []string, error) {
	if _, err := path.Match(only, ""); err != nil {
		return Plan{}, nil, fmt.Errorf("%w: bad device pattern %q", ErrPlan, only)
	}
	var notes, problems []string
	reserved := c.reservedKeys()
	byAddress := map[string]*Target{}
	plan := Plan{
		only: only, declared: map[memberKey]bool{}, declaredBinds: map[bindKey][]string{}, hasBinds: c.hasBinds(),
		inv: inv,
	}
	for i, r := range c.Rules {
		label := ruleLabel(i, r)
		matched := 0
		for _, d := range inv.Devices {
			if !r.matches(&d) {
				continue
			}
			if why := inactive(&d); why != "" {
				if r.names(d.Name) {
					problems = append(problems, fmt.Sprintf("%s: %s is %s", label, d.Name, why))
				} else {
					notes = append(notes, fmt.Sprintf("%s: skipped %s, which is %s", label, d.Name, why))
				}
				continue
			}
			rule := r
			if what, why := rule.strip(&d); why != "" {
				if r.names(d.Name) {
					problems = append(problems, fmt.Sprintf("%s: %s is %s", label, d.Name, why))
					continue
				}
				if len(rule.Settings) == 0 && len(rule.Reporting) == 0 && len(rule.Binds) == 0 {
					notes = append(notes, fmt.Sprintf("%s: skipped %s, which is %s", label, d.Name, why))
					continue
				}
				notes = append(notes, fmt.Sprintf("%s: skipped %s of %s, which is %s", label, what, d.Name, why))
			}
			matched++
			problems = append(problems, plan.addBinds(label, &d, rule.Binds)...)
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
	slices.SortFunc(plan.Binds, func(a, b DesiredBind) int {
		return cmp.Or(cmp.Compare(a.Source, b.Source), cmp.Compare(a.Endpoint, b.Endpoint), cmp.Compare(a.Key, b.Key))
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
				why := cannotJoin(&d)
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

// cannotJoin says why a device cannot be a group member: it is inactive, or
// battery powered, so that it would not receive a command sent to the group.
func cannotJoin(d *Device) string {
	if why := inactive(d); why != "" {
		return why
	}
	return battery(d)
}

func battery(d *Device) string {
	if d.Power == "Battery" {
		return "battery powered"
	}
	return ""
}

// strip removes from the rule what cannot be written to the device, which is
// settings and reporting for a battery powered device, since it sleeps and
// would not answer, and settings for one whose exposes Zigbee2MQTT generated.
// It says what it removed and why; the rule is unchanged if that is nothing.
func (r *Rule) strip(d *Device) (what, why string) {
	if why = battery(d); why != "" && (len(r.Settings) > 0 || len(r.Reporting) > 0) {
		what = "settings and reporting"
		switch {
		case len(r.Reporting) == 0:
			what = "settings"
		case len(r.Settings) == 0:
			what = "reporting"
		default:
		}
		r.Settings, r.Reporting = nil, nil
		return what, why
	}
	if why = unsettable(d); why != "" && len(r.Settings) > 0 {
		r.Settings = nil
		return "settings", why
	}
	return "", ""
}

// inactive says why a device is not one that Zigbee2MQTT can be asked to do
// anything with.
func inactive(d *Device) string {
	switch {
	case d.Type == typeCoordinator:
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
// Zigbee2MQTT lists, and bindings with the ones it recorded for their source
// device. If the file declares groups, every group, and every member of one,
// that it does not declare is reported as extra; once any rule declares a
// binding, so is every binding but those to the coordinator.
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
	for i := range p.Binds {
		b := &p.Binds[i]
		d := p.inv.Devices[slices.IndexFunc(p.inv.Devices, func(d Device) bool { return d.Address == b.Address })]
		items = append(items, d.compareBind(b))
	}
	extras := slices.Concat(p.extras(), p.bindExtras(coordinator))
	slices.SortFunc(extras, func(a, b Item) int {
		return cmp.Or(cmp.Compare(a.Device, b.Device), cmp.Compare(a.Key, b.Key))
	})
	return append(items, extras...)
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

// addBinds resolves the bindings a rule declares for a device, and records the
// clusters of each pair as declared whether or not -device selects the device,
// so that the filter does not make a pair look undeclared. Only a selected
// device's declarations can be problems.
func (p *Plan) addBinds(label string, d *Device, decls []BindDecl) []string {
	selected := p.only == "" || globMatch(p.only, d.Name)
	var problems []string
	for _, decl := range decls {
		want, why := p.resolveBind(d, decl)
		if len(why) > 0 {
			if selected {
				for _, w := range why {
					problems = append(problems, fmt.Sprintf("%s: %s: %s", label, d.Name, w))
				}
			}
			continue
		}
		want.Rule = label
		p.declaredBinds[want.key()] = want.Clusters
		if !selected {
			continue
		}
		if i := slices.IndexFunc(p.Binds, func(o DesiredBind) bool { return o.key() == want.key() }); i >= 0 {
			p.Binds[i] = want
		} else {
			p.Binds = append(p.Binds, want)
		}
	}
	return problems
}

// resolveBind checks a declared binding against the source device and finds its
// target. What the rules cannot fix is a problem; a target that is not there
// yet, or that cannot take the clusters, blocks the bind instead.
func (p *Plan) resolveBind(d *Device, decl BindDecl) (DesiredBind, []string) {
	want := DesiredBind{
		Source: d.Name, Address: d.Address, Endpoint: decl.Endpoint, Clusters: slices.Sorted(slices.Values(decl.Clusters)),
	}
	src, ok := d.Endpoints[strconv.Itoa(decl.Endpoint)]
	if !ok {
		return want, []string{fmt.Sprintf("has no endpoint %d", decl.Endpoint)}
	}
	var problems []string
	for _, c := range want.Clusters {
		if !slices.Contains(src.Clusters.Input, c) && !slices.Contains(src.Clusters.Output, c) {
			problems = append(problems, fmt.Sprintf("endpoint %d has no %s cluster", decl.Endpoint, c))
		}
	}
	if decl.To.Group != "" {
		i := slices.IndexFunc(p.inv.Groups, func(g Group) bool { return g.Name == decl.To.Group })
		if i < 0 {
			problems = append(problems, "Zigbee2MQTT has no group "+decl.To.Group)
			return want, problems
		}
		g := p.inv.Groups[i]
		want.Group, want.GroupID = g.Name, g.ID
		want.Target = "group " + strconv.Itoa(g.ID)
		want.Key = fmt.Sprintf("bind %d to group %s", decl.Endpoint, g.Name)
		for _, m := range g.Members {
			if o := p.inv.deviceAt(m.Address); o != nil {
				want.Others = append(want.Others, o.Name)
			}
		}
		return want, problems
	}
	to := decl.To
	want.TargetEndpoint = to.Endpoint
	want.Key = fmt.Sprintf("bind %d to %s %d", decl.Endpoint, to.Device, to.Endpoint)
	want.Target = to.Device + "/" + strconv.Itoa(to.Endpoint)
	i := slices.IndexFunc(p.inv.Devices, func(o Device) bool { return o.Name == to.Device })
	if i < 0 {
		want.Blocked = "target device is absent"
		return want, problems
	}
	t := &p.inv.Devices[i]
	if t.Type == typeCoordinator {
		return want, append(problems, "to.device "+to.Device+" is the coordinator, whose bindings zest leaves alone")
	}
	want.TargetAddress, want.Target = t.Address, endpointKey(t.Address, to.Endpoint)
	want.Others = []string{t.Name}
	target, has := t.Endpoints[strconv.Itoa(to.Endpoint)]
	switch why := inactive(t); {
	case why != "":
		want.Blocked = "target device is " + why
	case !has:
		want.Blocked = fmt.Sprintf("target device has no endpoint %d", to.Endpoint)
	default:
		var refused []string
		for _, c := range want.Clusters {
			if !src.canBind(target, c) {
				refused = append(refused, c)
			}
		}
		if len(refused) > 0 {
			want.Blocked = strings.Join(refused, ", ") +
				" is not an input of one endpoint and an output of the other, which Zigbee2MQTT needs to bind"
		}
	}
	return want, problems
}

// canBind reports whether Zigbee2MQTT binds the cluster from the endpoint to
// another device's: it must be an input of one and an output of the other.
func (e Endpoint) canBind(to Endpoint, cluster string) bool {
	return (slices.Contains(to.Clusters.Input, cluster) && slices.Contains(e.Clusters.Output, cluster)) ||
		(slices.Contains(e.Clusters.Input, cluster) && slices.Contains(to.Clusters.Output, cluster))
}

// bound lists the clusters Zigbee2MQTT recorded as bound from the endpoint to
// the target, sorted and without repeats.
func (e Endpoint) bound(target string) []string {
	var out []string
	for _, b := range e.Bindings {
		if b.Target.key() == target {
			out = append(out, b.Cluster)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (d *Device) compareBind(b *DesiredBind) Item {
	item := Item{
		Device: b.Source, Address: b.Address, Key: b.Key, Desired: strings.Join(b.Clusters, ", "), Rule: b.Rule,
		Target: b.Target, Others: b.Others, Bind: b, Actual: "-",
	}
	have := d.Endpoints[strconv.Itoa(b.Endpoint)].bound(b.Target)
	var seen []string
	for _, c := range b.Clusters {
		if slices.Contains(have, c) {
			seen = append(seen, c)
		} else {
			item.Unbound = append(item.Unbound, c)
		}
	}
	item.Status = StatusOK
	if len(item.Unbound) > 0 {
		if b.Blocked != "" {
			item.Status, item.Actual = StatusBlocked, b.Blocked
			return item
		}
		item.Status = StatusMissing
	}
	if len(seen) > 0 {
		item.Actual = strings.Join(seen, ", ")
	}
	return item
}

// bindExtras lists the bindings Zigbee2MQTT has recorded that no rule
// declares, and the clusters beyond the declared ones of a declared pair. A
// binding to the coordinator is left out, since reporting needs it, and so is
// a device that cannot be asked to do anything. Zigbee2MQTT leaves out a
// binding whose target is gone, so none is shown for one.
func (p *Plan) bindExtras(coordinator string) []Item {
	if !p.hasBinds {
		return nil
	}
	var items []Item
	for _, d := range p.inv.Devices {
		if inactive(&d) != "" || (p.only != "" && !globMatch(p.only, d.Name)) {
			continue
		}
		for _, endpoint := range slices.Sorted(maps.Keys(d.Endpoints)) {
			ep := d.Endpoints[endpoint]
			targets := map[string]BindingTarget{}
			for _, b := range ep.Bindings {
				if b.Target.Type == targetEndpoint && coordinator != "" && strings.EqualFold(b.Target.Address, coordinator) {
					continue
				}
				targets[b.Target.key()] = b.Target
			}
			for _, key := range slices.Sorted(maps.Keys(targets)) {
				declared := p.declaredBinds[bindKey{strings.ToLower(d.Address), endpoint, key}]
				extra := slices.DeleteFunc(ep.bound(key), func(c string) bool { return slices.Contains(declared, c) })
				if len(extra) == 0 {
					continue
				}
				items = append(items, Item{
					Device: d.Name, Address: d.Address, Key: p.describeTarget(endpoint, targets[key]), Desired: "-",
					Actual: strings.Join(extra, ", "), Status: StatusExtra, Target: key,
				})
			}
		}
	}
	return items
}

// describeTarget gives the key of a bind row for a target that the rules may
// not name, from the inventory if it knows the group or device.
func (p *Plan) describeTarget(endpoint string, t BindingTarget) string {
	if t.Type == typeGroup {
		name := strconv.Itoa(t.ID)
		if i := slices.IndexFunc(p.inv.Groups, func(g Group) bool { return g.ID == t.ID }); i >= 0 {
			name = p.inv.Groups[i].Name
		}
		return fmt.Sprintf("bind %s to group %s", endpoint, name)
	}
	name := t.Address
	if d := p.inv.deviceAt(t.Address); d != nil {
		name = d.Name
	}
	return fmt.Sprintf("bind %s to %s %d", endpoint, name, t.Endpoint)
}
