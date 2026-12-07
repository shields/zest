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
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	toGroup     = `{"type": "group", "id": %d}`
	toBulb      = `{"type": "endpoint", "ieee_address": "0x09", "endpoint": 11}`
	toCoord     = `{"type": "endpoint", "ieee_address": "0x00", "endpoint": 1}`
	remoteRules = `
rules:
  - name: Remote
    match: {name: hall/remote}
    binds:
      - {endpoint: 1, to: {group: hall/lights}, clusters: [genOnOff, genLevelCtrl]}
      - {endpoint: 2, to: {device: hall/bulb, endpoint: 11}, clusters: [genOnOff]}
`
)

func binding(cluster, target string) string {
	return fmt.Sprintf(`{"cluster": %q, "target": %s}`, cluster, target)
}

func group(id int) string { return fmt.Sprintf(toGroup, id) }

// bindDevices adds a battery remote with the given bindings on its endpoints 1
// and 2, a bulb that has endpoint 11, and a disabled remote that has a binding.
func bindDevices(ep1, ep2 string) string {
	remote := `{"friendly_name": "hall/remote", "ieee_address": "0x08", "type": "EndDevice",
		"power_source": "Battery", "supported": true, "interview_state": "SUCCESSFUL",
		"definition": {"model": "REMOTE", "vendor": "Acme", "exposes": []},
		"endpoints": {
			"1": {"clusters": {"input": ["genBasic"], "output": ["genOnOff", "genLevelCtrl", "genScenes"]},
				"bindings": [` + ep1 + `], "configured_reportings": []},
			"2": {"clusters": {"input": [], "output": ["genOnOff", "genLevelCtrl"]},
				"bindings": [` + ep2 + `], "configured_reportings": []}}}`
	bulb := `{"friendly_name": "hall/bulb", "ieee_address": "0x09", "type": "Router",
		"power_source": "Mains (single phase)", "supported": true, "interview_state": "SUCCESSFUL",
		"definition": {"model": "BULB", "vendor": "Acme", "exposes": []},
		"endpoints": {"11": {"clusters": {"input": ["genOnOff", "genLevelCtrl", "genScenes"], "output": []},
			"bindings": [], "configured_reportings": []}}}`
	old := `{"friendly_name": "hall/old-remote", "ieee_address": "0x0b", "type": "EndDevice",
		"power_source": "Battery", "supported": true, "interview_state": "SUCCESSFUL", "disabled": true,
		"definition": {"model": "REMOTE", "vendor": "Acme", "exposes": []},
		"endpoints": {"1": {"clusters": {"input": [], "output": ["genOnOff"]},
			"bindings": [` + binding("genOnOff", group(2)) + `], "configured_reportings": []}}}`
	return strings.TrimSuffix(inventory, "\n]") + ",\n" + remote + ",\n" + bulb + ",\n" + old + "]"
}

func bindFixture(t *testing.T, ep1, ep2 string) Inventory {
	t.Helper()
	inv := groupsFixture(t)
	d, err := ParseDevices([]byte(bindDevices(ep1, ep2)))
	if err != nil {
		t.Fatal(err)
	}
	inv.Devices = d
	return inv
}

func TestLoadBinds(t *testing.T) {
	t.Parallel()
	c := config(t, remoteRules)
	b := c.Rules[0].Binds
	if len(b) != 2 || b[0].Endpoint != 1 || b[0].To.Group != "hall/lights" ||
		!slices.Equal(b[0].Clusters, List{"genOnOff", "genLevelCtrl"}) ||
		b[1].To.Device != "hall/bulb" || b[1].To.Endpoint != 11 || !c.hasBinds() || !c.needsGroups() {
		t.Fatalf("%+v", b)
	}
	if config(t, "rules: [{match: {model: m}, settings: {a: 1}}]").hasBinds() {
		t.Fatal("binds without any")
	}
	const rule = "rules: [{match: {name: x}, binds: [%s]}]"
	for _, tc := range []struct{ bind, want string }{
		{"{endpoint: 0, to: {group: g}, clusters: [a]}", "rule 1: bind 1: endpoint must be 1 to 240"},
		{"{endpoint: 241, to: {group: g}, clusters: [a]}", "endpoint must be 1 to 240"},
		{"{endpoint: 1, clusters: [a]}", "bind 1: to needs exactly one of group and device"},
		{"{endpoint: 1, to: {group: g, device: d, endpoint: 1}, clusters: [a]}", "to needs exactly one"},
		{"{endpoint: 1, to: {group: g, endpoint: 1}, clusters: [a]}", "bind 1: to.endpoint is only for a device"},
		{"{endpoint: 1, to: {device: d}, clusters: [a]}", "bind 1: to.endpoint must be 1 to 240"},
		{"{endpoint: 1, to: {device: d, endpoint: 241}, clusters: [a]}", "to.endpoint must be 1 to 240"},
		{"{endpoint: 1, to: {device: 'a*', endpoint: 1}, clusters: [a]}", `to.device "a*" must be one name`},
		{"{endpoint: 1, to: {device: 'a?', endpoint: 1}, clusters: [a]}", "must be one name"},
		{"{endpoint: 1, to: {device: 'a[', endpoint: 1}, clusters: [a]}", "must be one name"},
		{`{endpoint: 1, to: {device: 'a\\', endpoint: 1}, clusters: [a]}`, "must be one name"},
		{"{endpoint: 1, to: {device: Coordinator, endpoint: 1}, clusters: [a]}", "to.device cannot be the coordinator"},
		{"{endpoint: 1, to: {device: coordinator, endpoint: 1}, clusters: [a]}", "cannot be the coordinator"},
		{
			"{endpoint: 1, to: {device: '0x00158D0001ABCDEF', endpoint: 1}, clusters: [a]}",
			"to.device 0x00158D0001ABCDEF must be a friendly name, not an address",
		},
		{
			"{endpoint: 1, to: {group: g}, clusters: [a]}, {endpoint: 2, to: {group: g}, clusters: [a]}, " +
				"{endpoint: 1, to: {group: g}, clusters: [b]}",
			"rule 1: bind 3: repeats the endpoint and target of an earlier bind",
		},
		{"{endpoint: 1, to: {group: g}}", "bind 1: no clusters"},
		{"{endpoint: 1, to: {group: g}, clusters: [1x]}", `"1x" must be a ZCL cluster name`},
		{"{endpoint: 1, to: {group: g}, clusters: [a, b, a]}", "cluster a is listed twice"},
		{"{endpoint: 1, to: {group: g}, clusters: [a], extra: 1}", "field extra not found"},
		{"{endpoint: 1, to: {group: g}, clusters: [a]}, {endpoint: 0, to: {group: g}, clusters: [a]}", "bind 2: endpoint"},
	} {
		_, err := Load(strings.NewReader(fmt.Sprintf(rule, tc.bind)))
		if !errors.Is(err, ErrConfig) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", tc.bind, err)
		}
	}
	config(t, fmt.Sprintf(rule, "{endpoint: 1, to: {device: d, endpoint: 1}, clusters: [a]}"))
}

func TestParseBindings(t *testing.T) {
	t.Parallel()
	d, err := ParseDevices([]byte(bindDevices(binding("genOnOff", group(7))+","+binding("genScenes", toBulb), "")))
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(d, func(d Device) bool { return d.Name == "hall/remote" })
	ep := d[i].Endpoints["1"]
	if !slices.Equal(ep.Clusters.Output, []string{"genOnOff", "genLevelCtrl", "genScenes"}) ||
		ep.Bindings[0].Target.key() != "group 7" || ep.Bindings[1].Target.key() != "0x09/11" ||
		!slices.Equal(ep.bound("0x09/11"), []string{"genScenes"}) {
		t.Fatalf("%+v", ep)
	}
}

func bindRows(items []Item) []string {
	var out []string
	for _, it := range items {
		if it.Bind != nil || it.Status == StatusExtra {
			out = append(out, strings.Join([]string{it.Device, it.Key, it.Desired, it.Actual, string(it.Status), it.Rule}, "|"))
		}
	}
	return out
}

func TestResolveBinds(t *testing.T) {
	t.Parallel()
	const rule = "rules: [{name: R, match: {name: %s}, binds: [%s]}]"
	for _, tc := range []struct {
		name, bind, problem, blocked string
	}{
		{
			"missing source endpoint", "{endpoint: 3, to: {group: hall/lights}, clusters: [genOnOff]}",
			"R: hall/remote: has no endpoint 3", "",
		},
		{
			"cluster on neither side", "{endpoint: 1, to: {group: hall/lights}, clusters: [genOnOff, haElectricalMeasurement]}",
			"hall/remote: endpoint 1 has no haElectricalMeasurement cluster", "",
		},
		{"input cluster of the source", "{endpoint: 1, to: {group: hall/lights}, clusters: [genBasic]}", "", ""},
		{
			"unknown group", "{endpoint: 1, to: {group: nope}, clusters: [genOnOff]}",
			"hall/remote: Zigbee2MQTT has no group nope", "",
		},
		{
			"absent target", "{endpoint: 1, to: {device: nowhere, endpoint: 1}, clusters: [genOnOff]}", "",
			"target device is absent",
		},
		{
			"disabled target", "{endpoint: 1, to: {device: attic/dimmer, endpoint: 1}, clusters: [genOnOff]}", "",
			"target device is disabled",
		},
		{
			"uninterviewed target", "{endpoint: 1, to: {device: garage/dimmer, endpoint: 1}, clusters: [genOnOff]}", "",
			"target device is not interviewed",
		},
		{
			"target without the endpoint", "{endpoint: 1, to: {device: hall/bulb, endpoint: 2}, clusters: [genOnOff]}", "",
			"target device has no endpoint 2",
		},
		{
			"direction",
			"{endpoint: 1, to: {device: hall/dimmer, endpoint: 1}, clusters: [genScenes, genOnOff, genLevelCtrl]}", "",
			"genLevelCtrl, genScenes is not an input of one endpoint and an output of the other, " +
				"which Zigbee2MQTT needs to bind",
		},
		{
			"one refused cluster",
			"{endpoint: 1, to: {device: hall/dimmer, endpoint: 1}, clusters: [genOnOff, genLevelCtrl]}", "",
			"genLevelCtrl is not an input of one endpoint and an output of the other, which Zigbee2MQTT needs to bind",
		},
		{
			"disabled target without the endpoint",
			"{endpoint: 1, to: {device: attic/dimmer, endpoint: 2}, clusters: [genOnOff]}", "", "target device is disabled",
		},
		{
			"uninterviewed target without the endpoint",
			"{endpoint: 1, to: {device: garage/dimmer, endpoint: 2}, clusters: [genOnOff]}", "",
			"target device is not interviewed",
		},
		{"direction ok", "{endpoint: 1, to: {device: hall/bulb, endpoint: 11}, clusters: [genScenes]}", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			plan, _, err := Resolve(config(t, fmt.Sprintf(rule, "hall/remote", tc.bind)), bindFixture(t, "", ""), "")
			if tc.problem != "" {
				if !errors.Is(err, ErrPlan) || !strings.Contains(err.Error(), tc.problem) {
					t.Fatal(err)
				}
				return
			}
			if err != nil || len(plan.Binds) != 1 || plan.Binds[0].Blocked != tc.blocked {
				t.Fatalf("%+v %v", plan.Binds, err)
			}
		})
	}
}

func TestBindToCoordinator(t *testing.T) {
	t.Parallel()
	built := &Config{Rules: []Rule{{
		Match: Match{Name: List{"hall/remote"}},
		Binds: []BindDecl{{Endpoint: 1, To: BindTo{Device: "Coordinator", Endpoint: 1}, Clusters: List{"genOnOff"}}},
	}}}
	_, _, err := Resolve(built, bindFixture(t, "", ""), "")
	if !errors.Is(err, ErrPlan) || !strings.Contains(err.Error(), "to.device Coordinator is the coordinator") {
		t.Fatal(err)
	}
}

func TestBindDirectionReversed(t *testing.T) {
	t.Parallel()
	c := config(t, "rules: [{match: {name: hall/dimmer}, binds: "+
		"[{endpoint: 1, to: {device: hall/remote, endpoint: 2}, clusters: [genOnOff]}]}]")
	plan, _, err := Resolve(c, bindFixture(t, "", ""), "")
	if err != nil || len(plan.Binds) != 1 || plan.Binds[0].Blocked != "" {
		t.Fatalf("%+v %v", plan.Binds, err)
	}
}

func TestResolveBindDetails(t *testing.T) {
	t.Parallel()
	plan, _, err := Resolve(config(t, remoteRules), bindFixture(t, "", ""), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Targets) != 1 || len(plan.Targets[0].Settings) != 0 || len(plan.Binds) != 2 {
		t.Fatalf("%+v", plan)
	}
	g, d := plan.Binds[0], plan.Binds[1]
	if g.Key != "bind 1 to group hall/lights" || g.Target != "group 1" || g.GroupID != 1 || g.Rule != "Remote" ||
		!slices.Equal(g.Others, []string{"hall/dimmer"}) || !slices.Equal(g.Clusters, []string{"genLevelCtrl", "genOnOff"}) ||
		d.Key != "bind 2 to hall/bulb 11" || d.Target != "0x09/11" || d.TargetAddress != "0x09" || d.TargetEndpoint != 11 ||
		!slices.Equal(d.Others, []string{"hall/bulb"}) || d.Group != "" {
		t.Fatalf("%+v", plan.Binds)
	}
}

func TestResolveBindMerge(t *testing.T) {
	t.Parallel()
	c := config(t, `
rules:
  - name: First
    match: {name: 'hall/rem*'}
    binds:
      - {endpoint: 1, to: {group: hall/lights}, clusters: [genOnOff, genScenes]}
  - name: Second
    match: {name: hall/remote}
    binds:
      - {endpoint: 1, to: {group: hall/lights}, clusters: [genLevelCtrl]}
`)
	inv := bindFixture(t, "", "")
	plan, notes, err := Resolve(c, inv, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Binds) != 1 || plan.Binds[0].Rule != "Second" ||
		!slices.Equal(plan.Binds[0].Clusters, []string{"genLevelCtrl"}) {
		t.Fatalf("%+v", plan.Binds)
	}
	if len(notes) != 0 {
		t.Fatal(notes)
	}
}

func TestResolveBindsDevice(t *testing.T) {
	t.Parallel()
	c := config(t, remoteRules+`
  - name: Dimmer
    match: {name: hall/dimmer}
    binds:
      - {endpoint: 1, to: {group: hall/lights}, clusters: [genOnOff]}
`)
	plan, _, err := Resolve(c, bindFixture(t, "", ""), "hall/dimmer")
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Binds) != 1 || plan.Binds[0].Source != "hall/dimmer" || len(plan.declaredBinds) != 3 {
		t.Fatalf("%+v %v", plan.Binds, plan.declaredBinds)
	}
	_, _, err = Resolve(c, bindFixture(t, "", ""), "hall/bulb")
	if !errors.Is(err, ErrPlan) || !strings.Contains(err.Error(), `-device "hall/bulb" matches none`) {
		t.Fatal(err)
	}
}

func TestBatteryRules(t *testing.T) {
	t.Parallel()
	const binds = "binds: [{endpoint: 1, to: {group: hall/lights}, clusters: [genOnOff]}]"
	const report = "reporting: [{endpoint: 1, cluster: genBasic, attribute: x, min: 1, max: 2}]"
	for _, tc := range []struct {
		name, rule, note, problem string
		binds                     int
	}{
		{
			"settings only by pattern", "match: {name: 'hall/rem*'}, settings: {a: 1}, ",
			"rule 1: skipped hall/remote, which is battery powered", "rule 1: matches no device", 0,
		},
		{
			"settings and binds by pattern", "match: {name: 'hall/rem*'}, settings: {a: 1}, " + binds,
			"rule 1: skipped settings of hall/remote, which is battery powered", "", 1,
		},
		{
			"reporting and binds by pattern", "match: {name: 'hall/rem*'}, " + report + ", " + binds,
			"rule 1: skipped reporting of hall/remote, which is battery powered", "", 1,
		},
		{
			"both and binds by pattern", "match: {name: 'hall/rem*'}, settings: {a: 1}, " + report + ", " + binds,
			"rule 1: skipped settings and reporting of hall/remote, which is battery powered", "", 1,
		},
		{"binds only by name", "match: {name: hall/remote}, " + binds, "", "", 1},
		{"settings by name", "match: {name: hall/remote}, settings: {a: 1}", "", "rule 1: hall/remote is battery powered", 0},
		{"reporting by name", "match: {name: hall/remote}, " + report, "", "rule 1: hall/remote is battery powered", 0},
		{
			"settings and binds by name", "match: {name: hall/remote}, settings: {a: 1}, " + binds, "",
			"rule 1: hall/remote is battery powered", 0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			plan, notes, err := Resolve(config(t, "rules: [{"+tc.rule+"}]"), bindFixture(t, "", ""), "")
			if tc.problem != "" {
				if !errors.Is(err, ErrPlan) || !strings.Contains(err.Error(), tc.problem) {
					t.Fatal(err)
				}
				return
			}
			var want []string
			if tc.note != "" {
				want = []string{tc.note}
			}
			if err != nil || len(plan.Binds) != tc.binds || !slices.Equal(notes, want) {
				t.Fatal(plan.Binds, notes, err)
			}
		})
	}
}

func TestCompareBinds(t *testing.T) {
	t.Parallel()
	ep1 := strings.Join([]string{
		binding("genOnOff", toCoord), binding("genOnOff", group(1)), binding("genOnOff", group(1)),
		binding("genScenes", group(1)),
		binding("genLevelCtrl", group(2)),
	}, ",")
	ep2 := strings.Join([]string{
		binding("genOnOff", toBulb), binding("genLevelCtrl", toBulb), binding("genOnOff", group(6)),
		binding("genOnOff", `{"type": "endpoint", "ieee_address": "0x77", "endpoint": 3}`),
	}, ",")
	inv := bindFixture(t, ep1, ep2)
	plan, _, err := Resolve(config(t, remoteRules), inv, "")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"hall/remote|bind 1 to group hall/lights|genLevelCtrl, genOnOff|genOnOff|missing|Remote",
		"hall/remote|bind 2 to hall/bulb 11|genOnOff|genOnOff|ok|Remote",
		"hall/remote|bind 1 to group hall/lights|-|genScenes|extra|",
		"hall/remote|bind 1 to group stray|-|genLevelCtrl|extra|",
		"hall/remote|bind 2 to 0x77 3|-|genOnOff|extra|",
		"hall/remote|bind 2 to group 6|-|genOnOff|extra|",
		"hall/remote|bind 2 to hall/bulb 11|-|genLevelCtrl|extra|",
	}
	items := Compare(plan, "0x00", nil)
	if got := bindRows(items); !slices.Equal(got, want) {
		t.Fatalf("got:\n%s", strings.Join(got, "\n"))
	}
	if items[0].Target != "group 1" || !slices.Equal(items[0].Unbound, []string{"genLevelCtrl"}) ||
		items[1].Unbound != nil ||
		!slices.Equal(items[0].Others, []string{"hall/dimmer"}) || items[len(items)-1].Target != "0x09/11" {
		t.Fatalf("%+v", items)
	}
	plan, _, err = Resolve(config(t, remoteRules+`
  - name: Dimmer
    match: {name: hall/dimmer}
    binds:
      - {endpoint: 1, to: {group: hall/lights}, clusters: [genOnOff]}
`), inv, "hall/dimmer")
	if err != nil {
		t.Fatal(err)
	}
	if got := bindRows(Compare(plan, "0x00", nil)); !slices.Equal(got, []string{
		"hall/dimmer|bind 1 to group hall/lights|genOnOff|-|missing|Dimmer",
	}) {
		t.Fatal(got)
	}
	plan, _, err = Resolve(config(t, remoteRules), inv, "hall/remote")
	if err != nil {
		t.Fatal(err)
	}
	got := bindRows(Compare(plan, "", nil))
	if len(got) != 8 || !slices.Contains(got, "hall/remote|bind 1 to Coordinator 1|-|genOnOff|extra|") {
		t.Fatal(got)
	}
}

const absentTarget = `rules: [{match: {name: hall/remote}, binds: [` +
	`{endpoint: 1, to: {device: nowhere, endpoint: 1}, clusters: [genOnOff]}]}]`

func TestCompareBlockedBind(t *testing.T) {
	t.Parallel()
	c := config(t, absentTarget)
	plan, _, err := Resolve(c, bindFixture(t, "", ""), "")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"hall/remote|bind 1 to nowhere 1|genOnOff|target device is absent|blocked|rule 1"}
	if got := bindRows(Compare(plan, "0x00", nil)); !slices.Equal(got, want) {
		t.Fatal(got)
	}
}

func TestCheckBinds(t *testing.T) {
	t.Parallel()
	z := newFake()
	z.inventory = bindDevices("", "")
	s := openSession(t, z)
	o, out := options(t, remoteRules)
	clean, err := Check(s, o)
	if err != nil || clean || !strings.HasSuffix(out.String(),
		"Bindings are compared with Zigbee2MQTT's record of them, not read from the devices.\n") {
		t.Fatal(clean, err, out)
	}
	o, out = options(t, hallGroup+settings+strings.Replace(remoteRules, "\nrules:\n", "", 1))
	if _, err = Check(s, o); err != nil || !strings.HasSuffix(out.String(),
		"Reporting, group membership and bindings are compared with Zigbee2MQTT's record of them, "+
			"not read from the devices.\n") {
		t.Fatal(err, out)
	}
	z = newFake()
	z.noGroups = true
	s = openSession(t, z)
	o, _ = options(t, remoteRules)
	if _, err = Check(s, o); !errors.Is(err, errNoGroups) {
		t.Fatal(err)
	}
}

func publishedBinds(z *fakeZ2M) []string {
	z.mu.Lock()
	defer z.mu.Unlock()
	var out []string
	for _, p := range z.published {
		if strings.HasPrefix(p, root+"bridge/request/device/bind ") {
			out = append(out, p)
		}
	}
	return out
}

func TestApplyBinds(t *testing.T) {
	t.Parallel()
	z := newFake()
	z.inventory = bindDevices(binding("genOnOff", group(1)), "")
	s := openSession(t, z)
	o, out := options(t, remoteRules)
	clean, err := Apply(t.Context(), s, o)
	if err != nil || !clean ||
		!strings.Contains(out.String(), "1/2 hall/remote bind 1 to group hall/lights: confirmed\n") ||
		!strings.HasSuffix(out.String(), "2/2 hall/remote bind 2 to hall/bulb 11: confirmed\n") {
		t.Fatal(clean, err, out)
	}
	sent := publishedBinds(z)
	if len(sent) != 2 ||
		!strings.Contains(sent[0], `{"clusters":["genLevelCtrl"],"from":"0x08","from_endpoint":1,"to":1,"transaction":"`) ||
		!strings.Contains(sent[1], `{"clusters":["genOnOff"],"from":"0x08","from_endpoint":2,"to":"0x09",`+
			`"to_endpoint":11,"transaction":"`) {
		t.Fatal(sent)
	}
	out.Reset()
	if clean, err = Apply(t.Context(), s, o); err != nil || !clean || out.String() != "Nothing to change.\n" {
		t.Fatal(clean, err, out)
	}
}

func TestApplyBindOutcomes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, mode, want string
		expires          func(*Timeouts) *time.Duration
	}{
		{"no answer", "silent", "failed: Zigbee2MQTT did not answer", func(t *Timeouts) *time.Duration { return &t.Bind }},
		{"refused", "error", "failed: Failed to bind", nil},
		{"partial", "partial", "failed: genLevelCtrl failed", nil},
		{"short", "short", "failed: Zigbee2MQTT did not bind genOnOff", nil},
		{
			"not recorded", "stale", "unconfirmed: zigbee2mqtt/bridge/devices does not show it",
			func(t *Timeouts) *time.Duration { return &t.Inventory },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			z := newFake()
			z.inventory = bindDevices("", "")
			z.bindMode = tc.mode
			s := openSession(t, z)
			o, out := options(t, remoteRules)
			if tc.expires != nil {
				*tc.expires(&o.Timeouts) = 50 * time.Millisecond
			}
			clean, err := Apply(t.Context(), s, o)
			if err != nil || clean || !strings.Contains(out.String(), "bind 1 to group hall/lights: "+tc.want) {
				t.Fatal(clean, err, out)
			}
		})
	}
	for name, setup := range map[string]func(*fakeZ2M){
		"refused": func(z *fakeZ2M) { z.failOn = "device/bind" },
		"breaks":  func(z *fakeZ2M) { z.bindMode = "break" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			z := newFake()
			z.inventory = bindDevices("", "")
			setup(z)
			s := openSession(t, z)
			o, out := options(t, remoteRules)
			if clean, err := Apply(t.Context(), s, o); err == nil || clean {
				t.Fatal(clean, err, out)
			}
		})
	}
}

func TestApplyBindBusy(t *testing.T) {
	t.Parallel()
	for name, busy := range map[string]string{"a member of the group": "hall/dimmer", "the target device": "hall/bulb"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			z := newFake()
			z.inventory = bindDevices("", "")
			z.states[busy] = map[string]any{"update": map[string]any{"state": "updating"}}
			s := openSession(t, z)
			o, out := options(t, remoteRules)
			clean, err := Apply(t.Context(), s, o)
			note := "note: " + busy + " has a firmware update in progress or queued, " +
				"so nothing that reaches it is written\n"
			if err != nil || !clean || !strings.Contains(out.String(), note) {
				t.Fatal(clean, err, out)
			}
			if sent := publishedBinds(z); len(sent) != 1 {
				t.Fatal(sent)
			}
		})
	}
}

func TestWriteOrder(t *testing.T) {
	t.Parallel()
	z := newFake()
	z.inventory = bindDevices("", "")
	z.groups = simpleGroups
	s := openSession(t, z)
	o, out := options(t, hallGroup+settings+strings.Replace(remoteRules, "\nrules:\n", "", 1))
	if clean, err := Apply(t.Context(), s, o); err != nil || !clean {
		t.Fatal(clean, err, out)
	}
	var topics []string
	z.mu.Lock()
	for _, p := range z.published {
		topic, _, _ := strings.Cut(p, " ")
		if !strings.Contains(topic, "/get") && topic != syncTopic {
			topics = append(topics, topic)
		}
	}
	z.mu.Unlock()
	want := []string{
		"zigbee2mqtt/0x01/set", "zigbee2mqtt/0x01/set", "zigbee2mqtt/0x02/set",
		"zigbee2mqtt/bridge/request/device/reporting/configure", "zigbee2mqtt/bridge/request/group/members/add",
		"zigbee2mqtt/bridge/request/device/bind", "zigbee2mqtt/bridge/request/device/bind",
	}
	if !slices.Equal(topics, want) {
		t.Fatal(topics)
	}
}

func TestStepBindGone(t *testing.T) {
	t.Parallel()
	z := newFake()
	z.inventory = bindDevices("", "")
	s := openSession(t, z)
	o, _ := options(t, remoteRules)
	p, err := s.plan(o)
	if err != nil {
		t.Fatal(err)
	}
	it := p.items[0]
	it.Address = "0x77"
	got, err := s.step(t.Context(), o, it)
	if err != nil || got.ok || got.text != "not written: no longer planned" {
		t.Fatal(got, err)
	}
	it = p.items[0]
	it.Bind = nil
	if got, err = s.step(t.Context(), o, it); err != nil || got.ok || got.text != "not written: no longer planned" {
		t.Fatal(got, err)
	}
	blocked, _ := options(t, absentTarget)
	if p, err = s.plan(blocked); err != nil {
		t.Fatal(err)
	}
	got, err = s.step(t.Context(), blocked, p.items[0])
	if err != nil || got.ok || got.text != "not written: target device is absent" {
		t.Fatal(got, err)
	}
}

func TestSameChangeTarget(t *testing.T) {
	t.Parallel()
	a := Item{Address: "0x08", Key: "k", Target: "group 1"}
	b := a
	if !sameChange(a, b) {
		t.Fatal("equal items differ")
	}
	b.Target = "group 2"
	if sameChange(a, b) {
		t.Fatal("a different target is the same change")
	}
}

func TestBindTopics(t *testing.T) {
	t.Parallel()
	if bindTopic != "bridge/request/device/bind" || bindAnswer != "zigbee2mqtt/bridge/response/device/bind" {
		t.Fatal(bindTopic, bindAnswer)
	}
	if DefaultTimeouts.Bind != 120*time.Second {
		t.Fatal(DefaultTimeouts.Bind)
	}
}

func TestApplyBindUsesBindTimeout(t *testing.T) {
	t.Parallel()
	z := newFake()
	z.inventory = bindDevices("", "")
	s := openSession(t, z)
	o, out := options(t, remoteRules)
	o.Timeouts.Member = time.Nanosecond
	if clean, err := Apply(t.Context(), s, o); err != nil || !clean {
		t.Fatal(clean, err, out)
	}
}

func TestBindRowsAreCaseInsensitive(t *testing.T) {
	t.Parallel()
	const toBulbLower = `{"type": "endpoint", "ieee_address": "0x0bb", "endpoint": 11}`
	text := strings.NewReplacer(`"0x08"`, `"0x0AA"`, `"0x09"`, `"0x0BB"`).Replace(
		bindDevices("", binding("genOnOff", toBulbLower)+","+binding("genLevelCtrl", toBulbLower)+","+
			binding("genOnOff", toCoord)))
	d, err := ParseDevices([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	inv := groupsFixture(t)
	inv.Devices = d
	plan, _, err := Resolve(config(t, remoteRules), inv, "")
	if err != nil {
		t.Fatal(err)
	}
	if plan.Binds[1].Target != "0x0bb/11" || plan.Binds[1].TargetAddress != "0x0BB" {
		t.Fatalf("%+v", plan.Binds[1])
	}
	want := []string{
		"hall/remote|bind 1 to group hall/lights|genLevelCtrl, genOnOff|-|missing|Remote",
		"hall/remote|bind 2 to hall/bulb 11|genOnOff|genOnOff|ok|Remote",
		"hall/remote|bind 2 to hall/bulb 11|-|genLevelCtrl|extra|",
	}
	if got := bindRows(Compare(plan, "0X00", nil)); !slices.Equal(got, want) {
		t.Fatalf("got:\n%s", strings.Join(got, "\n"))
	}
}

func TestResolveBindNamesAreExact(t *testing.T) {
	t.Parallel()
	inv := bindFixture(t, "", "")
	i := slices.IndexFunc(inv.Devices, func(d Device) bool { return d.Name == "hall/bulb" })
	near := inv.Devices[i]
	near.Name, near.Address = "hall/bulb2", "0x0c"
	inv.Devices = slices.Insert(inv.Devices, i, near)
	inv.Groups = []Group{{ID: 6, Name: "kitchen/big-light"}, {ID: 5, Name: "kitchen/big"}}
	const rule = "rules: [{match: {name: hall/remote}, binds: [%s]}]"
	plan, _, err := Resolve(config(t, fmt.Sprintf(rule,
		"{endpoint: 1, to: {group: kitchen/big}, clusters: [genOnOff]}, "+
			"{endpoint: 2, to: {device: hall/bulb, endpoint: 11}, clusters: [genOnOff]}")), inv, "")
	if err != nil {
		t.Fatal(err)
	}
	if g, d := plan.Binds[0], plan.Binds[1]; g.GroupID != 5 || g.Target != "group 5" || d.TargetAddress != "0x09" {
		t.Fatalf("%+v", plan.Binds)
	}
	plan, _, err = Resolve(config(t, fmt.Sprintf(rule,
		"{endpoint: 2, to: {device: '0x09', endpoint: 11}, clusters: [genOnOff]}")), inv, "")
	if err != nil || plan.Binds[0].Blocked != "target device is absent" || plan.Binds[0].Target != "0x09/11" {
		t.Fatalf("%+v %v", plan.Binds, err)
	}
}

func TestBindExtrasListClustersSorted(t *testing.T) {
	t.Parallel()
	const other = `{"type": "endpoint", "ieee_address": "0x77", "endpoint": 3}`
	inv := bindFixture(t, "", binding("genOnOff", other)+","+binding("genLevelCtrl", other)+","+binding("genOnOff", other))
	plan, _, err := Resolve(config(t, remoteRules), inv, "")
	if err != nil {
		t.Fatal(err)
	}
	got := bindRows(Compare(plan, "", nil))
	if !slices.Contains(got, "hall/remote|bind 2 to 0x77 3|-|genLevelCtrl, genOnOff|extra|") {
		t.Fatal(got)
	}
}

func TestBindsAreOrdered(t *testing.T) {
	t.Parallel()
	inv := bindFixture(t, "", "")
	i := slices.IndexFunc(inv.Devices, func(d Device) bool { return d.Name == "hall/remote" })
	inv.Devices[i].Endpoints["10"] = inv.Devices[i].Endpoints["2"]
	plan, _, err := Resolve(config(t, `
rules:
  - match: {name: hall/remote}
    binds:
      - {endpoint: 10, to: {group: hall/lights}, clusters: [genOnOff]}
      - {endpoint: 2, to: {device: hall/bulb, endpoint: 11}, clusters: [genOnOff]}
      - {endpoint: 2, to: {group: hall/lights}, clusters: [genOnOff]}
  - match: {name: hall/dimmer}
    binds:
      - {endpoint: 1, to: {group: hall/lights}, clusters: [genOnOff]}
`), inv, "")
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(plan.Binds))
	for _, b := range plan.Binds {
		got = append(got, b.Source+"|"+b.Key)
	}
	want := []string{
		"hall/dimmer|bind 1 to group hall/lights", "hall/remote|bind 2 to group hall/lights",
		"hall/remote|bind 2 to hall/bulb 11", "hall/remote|bind 10 to group hall/lights",
	}
	if !slices.Equal(got, want) {
		t.Fatal(got)
	}
}

func TestComparePartialBind(t *testing.T) {
	t.Parallel()
	plan, _, err := Resolve(config(t, remoteRules), bindFixture(t, binding("genLevelCtrl", group(1)), ""), "")
	if err != nil {
		t.Fatal(err)
	}
	items := Compare(plan, "", nil)
	const want = "hall/remote|bind 1 to group hall/lights|genLevelCtrl, genOnOff|genLevelCtrl|missing|Remote"
	if got := bindRows(items)[0]; got != want ||
		!slices.Equal(items[0].Unbound, []string{"genOnOff"}) {
		t.Fatalf("%s %v", got, items[0].Unbound)
	}
}

func TestCompareBlockedBindAlreadyRecorded(t *testing.T) {
	t.Parallel()
	const attic = `{"type": "endpoint", "ieee_address": "0x03", "endpoint": 1}`
	const rule = "rules: [{match: {name: hall/remote}, binds: [{endpoint: 2, to: {device: attic/dimmer, endpoint: 1}, " +
		"clusters: [%s]}]}]"
	inv := bindFixture(t, "", binding("genOnOff", attic))
	for clusters, want := range map[string]string{
		"genOnOff": "hall/remote|bind 2 to attic/dimmer 1|genOnOff|genOnOff|ok|rule 1",
		"genOnOff, genLevelCtrl": "hall/remote|bind 2 to attic/dimmer 1|genLevelCtrl, genOnOff|" +
			"target device is disabled|blocked|rule 1",
	} {
		plan, _, err := Resolve(config(t, fmt.Sprintf(rule, clusters)), inv, "")
		if err != nil {
			t.Fatal(err)
		}
		if got := bindRows(Compare(plan, "0x00", nil)); len(got) != 1 || got[0] != want {
			t.Fatal(got)
		}
	}
}

func TestBindProblemsOnlyForSelectedDevices(t *testing.T) {
	t.Parallel()
	c := config(t, "rules: [{match: {name: [hall/remote, hall/bulb]}, "+
		"binds: [{endpoint: 2, to: {group: hall/lights}, clusters: [genOnOff]}]}]")
	inv := bindFixture(t, "", "")
	plan, _, err := Resolve(c, inv, "hall/remote")
	if err != nil || len(plan.Binds) != 1 || len(plan.declaredBinds) != 1 {
		t.Fatalf("%+v %v", plan.Binds, err)
	}
	for _, only := range []string{"", "hall/bulb"} {
		if _, _, err = Resolve(c, inv, only); !errors.Is(err, ErrPlan) ||
			!strings.Contains(err.Error(), "hall/bulb: has no endpoint 2") {
			t.Fatal(only, err)
		}
	}
}

func TestAbsentTargetKeepsEndpoint(t *testing.T) {
	t.Parallel()
	plan, _, err := Resolve(config(t, absentTarget), bindFixture(t, "", ""), "")
	if err != nil || plan.Binds[0].Target != "nowhere/1" {
		t.Fatalf("%+v %v", plan.Binds, err)
	}
}
