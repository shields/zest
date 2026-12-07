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
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

const groupsInventory = `[
	{"id": 1, "friendly_name": "hall/lights", "members": [{"ieee_address": "0x01", "endpoint": 1}]},
	{"id": 2, "friendly_name": "stray", "members": [
		{"ieee_address": "0x02", "endpoint": 1}, {"ieee_address": "0x99", "endpoint": 3}]},
	{"id": 3, "friendly_name": "empty", "members": []},
	{"id": 901, "friendly_name": "default_bind_group", "members": [
		{"ieee_address": "0x01", "endpoint": 1}, {"ieee_address": "0x03", "endpoint": 1}]}
]`

const simpleGroups = `[{"id": 1, "friendly_name": "hall/lights", "members": [{"ieee_address": "0x01", "endpoint": 1}]}]`

const hallGroup = `
groups:
  - name: hall/lights
    members:
      - {name: hall/dimmer, endpoint: 1}
      - {name: hall/second, endpoint: 1}
`

func groupsFixture(t *testing.T) Inventory {
	t.Helper()
	inv := devices(t)
	groups, err := ParseGroups([]byte(groupsInventory))
	if err != nil {
		t.Fatal(err)
	}
	inv.Groups, inv.HaveGroups = groups, true
	return inv
}

func TestLoadGroups(t *testing.T) {
	t.Parallel()
	c := config(t, hallGroup+"\nrules: []")
	if len(c.Groups) != 1 || c.Groups[0].Name != "hall/lights" || len(c.Groups[0].Members) != 2 ||
		!slices.Equal(c.Groups[0].Members[0].Name, List{"hall/dimmer"}) || c.Groups[0].Members[1].Endpoint != 1 ||
		!c.needsGroups() {
		t.Fatalf("%+v", c.Groups)
	}
	if c = config(t, "groups: [{name: g}]"); len(c.Rules) != 0 || len(c.Groups[0].Members) != 0 {
		t.Fatalf("%+v", c)
	}
	if config(t, "rules: [{match: {model: m}, settings: {a: 1}}]").needsGroups() {
		t.Fatal("groups needed without any")
	}
	for _, tc := range []struct{ text, want string }{
		{"groups: []", "no rules"},
		{"groups: [{name: ''}]", "group 1: empty name"},
		{"groups: [{name: a}, {name: a}]", "group 2: a is declared twice"},
		{"groups: [{name: ''}, {name: ''}]", "group 2: empty name"},
		{"groups: [{name: a, members: [{endpoint: 1}]}]", "group 1 (a): a member needs a name"},
		{"groups: [{name: a, members: [{name: '[', endpoint: 1}]}]", `group 1 (a): bad name pattern "["`},
		{"groups: [{name: a, members: [{name: x}]}]", "group 1 (a): member x: endpoint must be 1 to 240"},
		{"groups: [{name: a, members: [{name: [x, y], endpoint: 241}]}]", "member x, y: endpoint must be 1 to 240"},
		{"groups: [{name: a, members: [{name: x, endpoint: 1, extra: 2}]}]", "field extra not found"},
		{
			"{groups: [{name: ''}], rules: [{match: {model: m}}]}",
			"rule 1: no settings, reporting or binds\n  group 1: empty name",
		},
	} {
		_, err := Load(strings.NewReader(tc.text))
		if !errors.Is(err, ErrConfig) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", tc.text, err)
		}
	}
}

func TestParseGroups(t *testing.T) {
	t.Parallel()
	groups, err := ParseGroups([]byte(groupsInventory))
	if err != nil || len(groups) != 4 || groups[1].Name != "stray" || groups[1].Members[1].Endpoint != 3 ||
		!groups[1].has("0X02", 1) || groups[1].has("0x02", 2) || groups[1].has("0x03", 1) {
		t.Fatal(groups, err)
	}
	if _, err = ParseGroups([]byte("{")); err == nil || !strings.Contains(err.Error(), "bridge/groups") {
		t.Fatal(err)
	}
}

func member(m DesiredMember) string {
	return fmt.Sprintf("%s|%d|%s|%s|%d|%s", m.Group, m.GroupID, m.Name, m.Address, m.Endpoint, m.Blocked)
}

func TestResolveGroups(t *testing.T) {
	t.Parallel()
	const hall = "groups: [{name: hall/lights, members: [%s]}]"
	for _, tc := range []struct {
		name, members, only string
		notes, wantMembers  []string
		problem             string
	}{
		{
			name: "exact names", members: "{name: hall/second, endpoint: 1}, {name: hall/dimmer, endpoint: 1}",
			wantMembers: []string{"hall/lights|1|hall/dimmer|0x01|1|", "hall/lights|1|hall/second|0x02|1|"},
		},
		{
			name: "pattern skips what cannot join", members: "{name: 'hall/*', endpoint: 1}",
			wantMembers: []string{"hall/lights|1|hall/dimmer|0x01|1|", "hall/lights|1|hall/second|0x02|1|"},
			notes:       []string{"group hall/lights: skipped hall/sensor, which is battery powered"},
		},
		{
			name: "pattern for an endpoint the devices lack", members: "{name: 'hall/*', endpoint: 2}",
			notes: []string{
				"group hall/lights: skipped hall/dimmer, which has no endpoint 2",
				"group hall/lights: skipped hall/second, which has no endpoint 2",
				"group hall/lights: skipped hall/sensor, which is battery powered",
			},
		},
		{
			name: "named devices that cannot join",
			members: "{name: attic/dimmer, endpoint: 1}, {name: hall/dimmer, endpoint: 2}, " +
				"{name: Coordinator, endpoint: 1}",
			wantMembers: []string{
				"hall/lights|1|Coordinator|0x00|1|device is the coordinator",
				"hall/lights|1|attic/dimmer|0x03|1|device is disabled",
				"hall/lights|1|hall/dimmer|0x01|2|device has no endpoint 2",
			},
		},
		{
			name: "entries that match nothing", members: "{name: nowhere, endpoint: 1}, {name: [a, b], endpoint: 4}",
			wantMembers: []string{"hall/lights|1|a, b||4|matches no device", "hall/lights|1|nowhere||1|matches no device"},
		},
		{
			name:        "duplicates join once",
			members:     "{name: hall/dimmer, endpoint: 1}, {name: ['hall/d*', hall/dimmer], endpoint: 1}",
			wantMembers: []string{"hall/lights|1|hall/dimmer|0x01|1|"},
		},
		{
			name:        "a name after a pattern that skipped it",
			members:     "{name: 'hall/sen*', endpoint: 1}, {name: hall/sensor, endpoint: 1}",
			wantMembers: []string{"hall/lights|1|hall/sensor|0x05|1|device is battery powered"},
			notes:       []string{"group hall/lights: skipped hall/sensor, which is battery powered"},
		},
		{
			name:        "one note for a device that two patterns skip",
			members:     "{name: 'hall/*', endpoint: 1}, {name: 'hall/s*', endpoint: 1}",
			wantMembers: []string{"hall/lights|1|hall/dimmer|0x01|1|", "hall/lights|1|hall/second|0x02|1|"},
			notes:       []string{"group hall/lights: skipped hall/sensor, which is battery powered"},
		},
		{
			name: "-device drops orphans", members: "{name: 'hall/*', endpoint: 1}, {name: nowhere, endpoint: 1}",
			only: "hall/second", wantMembers: []string{"hall/lights|1|hall/second|0x02|1|"},
			notes: []string{"group hall/lights: skipped hall/sensor, which is battery powered"},
		},
		{
			name: "-device matches no member", members: "{name: hall/dimmer, endpoint: 1}", only: "hall/second",
			problem: `-device "hall/second" matches none`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			plan, notes, err := Resolve(config(t, fmt.Sprintf(hall, tc.members)), groupsFixture(t), tc.only)
			if tc.problem != "" {
				if !errors.Is(err, ErrPlan) || !strings.Contains(err.Error(), tc.problem) {
					t.Fatal(err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, m := range plan.Members {
				got = append(got, member(m))
			}
			if !slices.Equal(got, tc.wantMembers) || !slices.Equal(notes, tc.notes) {
				t.Fatalf("members %q notes %q", got, notes)
			}
		})
	}
	_, _, err := Resolve(config(t, "groups: [{name: nope}, {name: hall/lights}]"), groupsFixture(t), "")
	if !errors.Is(err, ErrPlan) || !strings.Contains(err.Error(), "group nope: Zigbee2MQTT has no such group") {
		t.Fatal(err)
	}
}

// rows renders the items as one line each, so a comparison needs no layout.
func rows(items []Item) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = strings.Join([]string{it.Device, it.Key, it.Desired, it.Actual, string(it.Status), it.Rule}, "|")
	}
	return out
}

func TestCompareGroups(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, text, only string
		want             []string
	}{
		{"members and extras", hallGroup, "", []string{
			"hall/dimmer|member 1 of hall/lights|member|member|ok|group hall/lights",
			"hall/second|member 1 of hall/lights|member|-|missing|group hall/lights",
			"0x99|member 3 of stray|-|member|extra|",
			"empty|group|-|0 members|extra|",
			"hall/dimmer|member 1 of default_bind_group|-|member|extra|",
			"hall/second|member 1 of stray|-|member|extra|",
			"stray|group|-|2 members|extra|",
		}},
		{"-device", hallGroup, "hall/second", []string{
			"hall/second|member 1 of hall/lights|member|-|missing|group hall/lights",
			"hall/second|member 1 of stray|-|member|extra|",
		}},
		{"the default bind group declared", `
groups:
  - {name: default_bind_group, members: [{name: hall/dimmer, endpoint: 1}]}
  - {name: hall/lights, members: [{name: hall/dimmer, endpoint: 1}]}
  - {name: stray}
  - {name: empty}
`, "", []string{
			"hall/dimmer|member 1 of default_bind_group|member|member|ok|group default_bind_group",
			"hall/dimmer|member 1 of hall/lights|member|member|ok|group hall/lights",
			"0x99|member 3 of stray|-|member|extra|",
			"hall/second|member 1 of stray|-|member|extra|",
		}},
		{"blocked entries", `
groups:
  - {name: hall/lights, members: [{name: nowhere, endpoint: 1}, {name: attic/dimmer, endpoint: 1}]}
`, "", []string{
			"attic/dimmer|member 1 of hall/lights|member|device is disabled|blocked|group hall/lights",
			"nowhere|member 1 of hall/lights|member|matches no device|blocked|group hall/lights",
			"0x99|member 3 of stray|-|member|extra|",
			"empty|group|-|0 members|extra|",
			"hall/dimmer|member 1 of default_bind_group|-|member|extra|",
			"hall/dimmer|member 1 of hall/lights|-|member|extra|",
			"hall/second|member 1 of stray|-|member|extra|",
			"stray|group|-|2 members|extra|",
		}},
		{"a file without groups", "rules: [{match: {name: hall/second}, settings: {rampRate: 10}}]", "", []string{
			"hall/second|rampRate|10|10|ok|rule 1",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			plan, _, err := Resolve(config(t, tc.text), groupsFixture(t), tc.only)
			if err != nil {
				t.Fatal(err)
			}
			states := map[string]map[string]any{"hall/second": {"rampRate": 10.0}}
			if got := rows(Compare(plan, "0x00", states)); !slices.Equal(got, tc.want) {
				t.Fatalf("got:\n%s", strings.Join(got, "\n"))
			}
		})
	}
}

func TestCheckGroups(t *testing.T) {
	t.Parallel()
	s := openSession(t, newFake())
	o, out := options(t, hallGroup)
	clean, err := Check(s, o)
	if err != nil || clean {
		t.Fatal(clean, err)
	}
	space := regexp.MustCompile(`  +`)
	var lines []string
	for line := range strings.Lines(out.String()) {
		lines = append(lines, space.ReplaceAllString(strings.TrimSuffix(line, "\n"), "|"))
	}
	if len(lines) != 9 || lines[0] != "DEVICE|KEY|DESIRED|ACTUAL|STATUS|RULE" ||
		lines[2] != "hall/second|member 1 of hall/lights|member|-|missing|group hall/lights" ||
		lines[3] != "0x99|member 3 of stray|-|member|extra" ||
		lines[8] != "Group membership is compared with Zigbee2MQTT's record of it, not read from the devices." {
		t.Fatalf("got:\n%s", out)
	}
	o, out = options(t, hallGroup+settings)
	if _, err = Check(s, o); err != nil || !strings.HasSuffix(out.String(),
		"Reporting and group membership are compared with Zigbee2MQTT's record of them, not read from the devices.\n") {
		t.Fatal(err, out)
	}
}

func TestGroupsNeeded(t *testing.T) {
	t.Parallel()
	z := newFake()
	z.noGroups = true
	s := openSession(t, z)
	o, out := options(t, hallGroup)
	if _, err := Check(s, o); !errors.Is(err, errNoGroups) {
		t.Fatal(err)
	}
	if _, err := Apply(t.Context(), s, o); !errors.Is(err, errNoGroups) || out.Len() != 0 {
		t.Fatal(err, out)
	}
	o, _ = options(t, "rules: [{match: {name: hall/second}, settings: {rampRate: 10}}]")
	if clean, err := Check(s, o); err != nil || !clean {
		t.Fatal(clean, err)
	}
}

func TestBadGroups(t *testing.T) {
	t.Parallel()
	s := openSession(t, newFake())
	s.handle(Packet{groupsTopic, []byte("bad"), true})
	o, _ := options(t, hallGroup)
	if _, err := Check(s, o); err == nil || !strings.Contains(err.Error(), "bridge/groups") {
		t.Fatal(err)
	}
	o, _ = options(t, "rules: [{match: {name: hall/second}, settings: {rampRate: 10}}]")
	if clean, err := Check(s, o); err != nil || !clean {
		t.Fatal(clean, err)
	}
}

func TestResponseData(t *testing.T) {
	t.Parallel()
	s := openSession(t, newFake())
	s.handle(Packet{memberAnswer, []byte(`{"status": "ok", "transaction": 7, "data": {"clusters": ["genOnOff"],
		"failed": [{"cluster": "x"}]}}`), true})
	s.handle(Packet{memberAnswer, []byte(`{"status": "ok", "transaction": 8, "data": {"clusters": ["genOnOff"],
		"failed": [{"cluster": "x"}]}}`), false})
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.responses["8"]
	_, retained := s.responses["7"]
	if retained || !ok || r.Status != "ok" || !slices.Equal(r.Clusters, []string{"genOnOff"}) || len(r.Failed) != 1 {
		t.Fatal(s.responses)
	}
}

func TestApplyMembers(t *testing.T) {
	t.Parallel()
	z := newFake()
	z.groups = simpleGroups
	s := openSession(t, z)
	o, out := options(t, hallGroup)
	clean, err := Apply(t.Context(), s, o)
	if err != nil || !clean || !strings.HasSuffix(out.String(), "1/1 hall/second member 1 of hall/lights: confirmed\n") {
		t.Fatal(clean, err, out)
	}
	z.mu.Lock()
	published := strings.Join(z.published, "\n")
	z.mu.Unlock()
	if !strings.Contains(published, `zigbee2mqtt/bridge/request/group/members/add {"device":"0x02","endpoint":1,`+
		`"group":1,"transaction":"`) {
		t.Fatal(published)
	}
	out.Reset()
	if clean, err = Apply(t.Context(), s, o); err != nil || !clean || out.String() != "Nothing to change.\n" {
		t.Fatal(clean, err, out)
	}
}

func TestApplyMemberOutcomes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		setup   func(*fakeZ2M)
		expires func(*Timeouts) *time.Duration
		want    string
	}{
		{
			"no answer", func(z *fakeZ2M) { z.member = "silent" }, func(t *Timeouts) *time.Duration { return &t.Member },
			"failed: Zigbee2MQTT did not answer",
		},
		{"refused", func(z *fakeZ2M) { z.member = "error" }, nil, "failed: Group 'x' does not exist"},
		{
			"not recorded", func(z *fakeZ2M) { z.member = "stale" },
			func(t *Timeouts) *time.Duration { return &t.Inventory },
			"unconfirmed: zigbee2mqtt/bridge/groups does not show it",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			z := newFake()
			z.groups = simpleGroups
			tc.setup(z)
			s := openSession(t, z)
			o, out := options(t, hallGroup)
			if tc.expires != nil {
				*tc.expires(&o.Timeouts) = 50 * time.Millisecond
			}
			clean, err := Apply(t.Context(), s, o)
			if err != nil || clean || !strings.Contains(out.String(), ": "+tc.want) {
				t.Fatal(clean, err, out)
			}
		})
	}
	for name, setup := range map[string]func(*fakeZ2M){
		"refused": func(z *fakeZ2M) { z.failOn = "members/add" },
		"breaks":  func(z *fakeZ2M) { z.member = "break" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			z := newFake()
			z.groups = simpleGroups
			setup(z)
			s := openSession(t, z)
			o, out := options(t, hallGroup)
			if clean, err := Apply(t.Context(), s, o); err == nil || clean {
				t.Fatal(clean, err, out)
			}
		})
	}
}

func TestApplyMemberBusy(t *testing.T) {
	t.Parallel()
	z := newFake()
	z.groups = simpleGroups
	z.states["hall/second"]["update"] = map[string]any{"state": "updating"}
	s := openSession(t, z)
	o, out := options(t, hallGroup)
	clean, err := Apply(t.Context(), s, o)
	if err != nil || !clean || !strings.HasSuffix(out.String(), "note: hall/second has a firmware update in progress "+
		"or queued, so nothing is written to it\nNothing can be written now.\n") {
		t.Fatal(clean, err, out)
	}
}

func TestApplyOnlyExtras(t *testing.T) {
	t.Parallel()
	z := newFake()
	s := openSession(t, z)
	o, out := options(t, "groups: [{name: hall/lights, members: [{name: hall/dimmer, endpoint: 1}]}]")
	clean, err := Apply(t.Context(), s, o)
	if err != nil || clean || !strings.Contains(out.String(), "  2 members  extra\n") ||
		!strings.HasSuffix(out.String(), "extra\nNothing can be written now.\n") {
		t.Fatal(clean, err, out)
	}
	z.mu.Lock()
	defer z.mu.Unlock()
	if len(z.published) != 1 {
		t.Fatal(z.published)
	}
}

func TestStepUnwritable(t *testing.T) {
	t.Parallel()
	s := openSession(t, newFake())
	o, _ := options(t, `groups: [{name: hall/lights, members: [{name: nowhere, endpoint: 1}]}]`)
	p, err := s.plan(o)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		status Status
		want   string
	}{
		{StatusBlocked, "not written: matches no device"},
		{StatusExtra, "not written: zest reports this and removes nothing"},
	} {
		i := slices.IndexFunc(p.items, func(it Item) bool { return it.Status == tc.status })
		if i < 0 {
			t.Fatal(tc.status, p.items)
		}
		if got, err := s.step(t.Context(), o, p.items[i]); err != nil || got.ok || got.text != tc.want {
			t.Fatal(tc.status, got, err)
		}
	}
	extra := p.items[slices.IndexFunc(p.items, func(it Item) bool { return it.Status == StatusExtra })]
	extra.Setting = &Setting{}
	if got, err := s.step(t.Context(), o, extra); err != nil || got.ok || got.text != "not written: no longer planned" {
		t.Fatal(got, err)
	}
	gone := Item{Address: "0x77", Key: "member 1 of nowhere", Member: &DesiredMember{}}
	if got, err := s.step(t.Context(), o, gone); err != nil || got.ok || got.text != "not written: no longer planned" {
		t.Fatal(got, err)
	}
}

func TestWritableOthers(t *testing.T) {
	t.Parallel()
	p := planned{view: view{states: map[string]map[string]any{
		"hall/second": {"update": map[string]any{"state": "scheduled"}},
	}, inv: Inventory{Devices: []Device{{Name: "hall/second"}}}}}
	var sb strings.Builder
	out := &printer{w: &sb}
	todo := []Item{
		{Device: "hall/dimmer", Others: []string{"hall/other", "hall/second"}, Status: StatusMissing},
		{Device: "hall/third", Others: []string{"hall/other"}, Status: StatusMissing},
		{Device: "hall/second", Status: StatusMissing},
		{Device: "extra", Status: StatusExtra},
		{Device: "blocked", Status: StatusBlocked},
	}
	got := p.writable(todo, out)
	if len(got) != 1 || got[0].Device != "hall/third" {
		t.Fatal(got)
	}
	if w := sb.String(); w != "note: hall/second has a firmware update in progress or queued, "+
		"so nothing is written to it\nnote: hall/second has a firmware update in progress or queued, "+
		"so nothing that reaches it is written\n" {
		t.Fatal(w)
	}
}

// multiInventory adds a device that has endpoints 2 and 11.
func multiInventory() string {
	multi := strings.Replace(dimmer("hall/multi", "0x07", ""), `"endpoints": {"1":`,
		`"endpoints": {"2": {}, "11": {}, "1":`, 1)
	return strings.TrimSuffix(inventory, "\n]") + ",\n" + multi + "]"
}

func TestMemberEndpoints(t *testing.T) {
	t.Parallel()
	inv := devices(t)
	d, err := ParseDevices([]byte(multiInventory()))
	if err != nil {
		t.Fatal(err)
	}
	inv.Devices, inv.Groups, inv.HaveGroups = d, []Group{{ID: 1, Name: "hall/lights"}}, true
	plan, _, err := Resolve(config(t,
		"groups: [{name: hall/lights, members: [{name: hall/multi, endpoint: 11}, {name: hall/multi, endpoint: 2}]}]"),
		inv, "")
	if err != nil {
		t.Fatal(err)
	}
	got := make([]int, 0, len(plan.Members))
	for _, m := range plan.Members {
		got = append(got, m.Endpoint)
	}
	if !slices.Equal(got, []int{2, 11}) {
		t.Fatal(got)
	}

	z := newFake()
	z.inventory = multiInventory()
	z.groups = simpleGroups
	s := openSession(t, z)
	o, out := options(t, "groups: [{name: hall/lights, members: [{name: hall/dimmer, endpoint: 1}, "+
		"{name: hall/multi, endpoint: 11}]}]")
	if clean, err := Apply(t.Context(), s, o); err != nil || !clean {
		t.Fatal(clean, err, out)
	}
	z.mu.Lock()
	defer z.mu.Unlock()
	if published := strings.Join(z.published, "\n"); !strings.Contains(published, `{"device":"0x07","endpoint":11,`) {
		t.Fatal(published)
	}
}

func TestMemberAddressCase(t *testing.T) {
	t.Parallel()
	inv := groupsFixture(t)
	inv.Groups = []Group{{ID: 1, Name: "hall/lights", Members: []Member{{Address: "0X01", Endpoint: 1}}}}
	plan, _, err := Resolve(config(t, "groups: [{name: hall/lights, members: [{name: hall/dimmer, endpoint: 1}]}]"),
		inv, "")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"hall/dimmer|member 1 of hall/lights|member|member|ok|group hall/lights"}
	if got := rows(Compare(plan, "0x00", nil)); !slices.Equal(got, want) {
		t.Fatal(got)
	}
}

func TestBlockedIsNotClean(t *testing.T) {
	t.Parallel()
	for name, members := range map[string]string{
		"alone":        "{name: hall/dimmer, endpoint: 1}, {name: nowhere, endpoint: 1}",
		"with a write": "{name: hall/dimmer, endpoint: 1}, {name: hall/second, endpoint: 1}, {name: nowhere, endpoint: 1}",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			z := newFake()
			z.groups = simpleGroups
			s := openSession(t, z)
			o, out := options(t, "groups: [{name: hall/lights, members: ["+members+"]}]")
			if clean, err := Apply(t.Context(), s, o); err != nil || clean {
				t.Fatal(clean, err, out)
			}
		})
	}
}

func TestPatternBatteryMemberIsNotExtra(t *testing.T) {
	t.Parallel()
	inv := groupsFixture(t)
	inv.Groups = []Group{{ID: 1, Name: "hall/lights", Members: []Member{{Address: "0x05", Endpoint: 1}}}}
	plan, _, err := Resolve(config(t, "groups: [{name: hall/lights, members: [{name: 'hall/sen*', endpoint: 1}]}]"),
		inv, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := rows(Compare(plan, "0x00", nil)); len(got) != 0 {
		t.Fatal(got)
	}
}
