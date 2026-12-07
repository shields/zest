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
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeZ2M answers zest the way Zigbee2MQTT does: it replays retained state on
// subscription, echoes the fence, publishes state after a /set or /get, and
// answers reporting requests.
type fakeZ2M struct {
	in        chan Packet
	inventory string
	groups    string
	bridge    string
	states    map[string]map[string]any
	names     map[string]string

	noSync    bool
	noDevices bool
	noGroups  bool
	member    string
	bindMode  string
	set       string
	get       string
	report    string
	failOn    string
	subErr    error
	beforeSet func()

	mu        sync.Mutex
	published []string
}

func newFake() *fakeZ2M {
	return &fakeZ2M{
		in: make(chan Packet, 64), inventory: inventory, groups: groupsInventory, bridge: `{"state":"online"}`,
		states: map[string]map[string]any{
			"hall/dimmer": {"rampRate": 10, "mode": "Dimmer", "limit": 5, "update": map[string]any{"state": "idle"}},
			"hall/second": {"rampRate": 10, "mode": "On/Off"},
		},
		names: map[string]string{"0x01": "hall/dimmer", "0x02": "hall/second"},
		set:   "echo", get: "echo", report: "ok", member: "ok", bindMode: "ok",
	}
}

func (z *fakeZ2M) push(topic string, body any, retained bool) {
	data, ok := body.([]byte)
	if !ok {
		data, _ = json.Marshal(body)
	}
	z.in <- Packet{topic, data, retained}
}

func (z *fakeZ2M) Subscribe(context.Context, []string) error {
	if z.subErr != nil {
		return z.subErr
	}
	if z.bridge != "" {
		z.push(bridgeTopic, []byte(z.bridge), true)
	}
	if !z.noDevices {
		z.push(devicesTopic, []byte(z.inventory), true)
	}
	if !z.noGroups {
		z.push(groupsTopic, []byte(z.groups), true)
	}
	for name, state := range z.states {
		z.push(root+name, state, true)
	}
	z.push("elsewhere", []byte("ignored"), false)
	z.push(root+"bridge/info", []byte("ignored"), true)
	z.push(reportingAnswer, []byte("stale"), true)
	z.push(memberAnswer, []byte("stale"), true)
	z.push(bindAnswer, []byte("stale"), true)
	return nil
}

func (z *fakeZ2M) Publish(_ context.Context, topic string, data []byte, _ bool) error {
	z.mu.Lock()
	z.published = append(z.published, topic+" "+string(data))
	z.mu.Unlock()
	if z.failOn != "" && strings.HasSuffix(topic, z.failOn) {
		return errDenied
	}
	var body map[string]any
	json.Unmarshal(data, &body)
	address, command, _ := strings.Cut(strings.TrimPrefix(topic, root), "/")
	name := z.names[address]
	switch {
	case topic == syncTopic:
		if !z.noSync {
			z.push(syncTopic, data, false)
		}
	case command == "set":
		if z.beforeSet != nil {
			z.beforeSet()
		}
		z.answer(name, z.set, body)
	case command == "get":
		z.answer(name, z.get, nil)
	case topic == root+reportingTopic:
		z.configure(body)
	case topic == root+memberTopic:
		z.join(body)
	case topic == root+bindTopic:
		z.bind(body)
	default:
	}
	return nil
}

func (z *fakeZ2M) answer(name, mode string, values map[string]any) {
	state := z.states[name]
	switch mode {
	case "echo":
		maps.Copy(state, values)
	case "wrong":
		state = map[string]any{"rampRate": 99, "mode": "Dimmer", "limit": 99}
	case "break":
		z.push(devicesTopic, []byte("bad"), true)
		return
	default:
		return
	}
	z.push(root+name, state, true)
}

func (z *fakeZ2M) configure(body map[string]any) {
	tx := body["transaction"]
	switch z.report {
	case "ok", "unbound":
		entry, _ := json.Marshal(map[string]any{
			"cluster": body["cluster"], "attribute": body["attribute"],
			"minimum_report_interval": body["minimum_report_interval"],
			"maximum_report_interval": body["maximum_report_interval"],
			"reportable_change":       body["reportable_change"],
		})
		configured := strings.Replace(z.inventory, reporting, string(entry), 1)
		if z.report == "ok" {
			configured = strings.Replace(configured, `"bindings": []`, coordinatorBindings, 1)
		}
		z.push(devicesTopic, []byte(configured), true)
		z.push(reportingAnswer, map[string]any{"status": "ok", "transaction": tx}, false)
	case "stale":
		z.push(reportingAnswer, map[string]any{"status": "ok", "transaction": tx}, false)
	case "error":
		z.push(reportingAnswer, map[string]any{
			"status": "error", "error": "Device did not respond", "transaction": tx,
		}, false)
	case "break":
		z.push(reportingAnswer, []byte("bad"), false)
	default:
	}
}

// join answers a members/add request. Like Zigbee2MQTT it answers first and
// republishes bridge/groups afterwards.
func (z *fakeZ2M) join(body map[string]any) {
	tx := body["transaction"]
	switch z.member {
	case "ok":
		var req struct {
			Group    int    `json:"group"`
			Device   string `json:"device"`
			Endpoint int    `json:"endpoint"`
		}
		raw, _ := json.Marshal(body)
		json.Unmarshal(raw, &req)
		var groups []Group
		json.Unmarshal([]byte(z.groups), &groups)
		for i := range groups {
			if groups[i].ID == req.Group {
				groups[i].Members = append(groups[i].Members, Member{Address: req.Device, Endpoint: req.Endpoint})
			}
		}
		data, _ := json.Marshal(groups)
		z.groups = string(data)
		z.push(memberAnswer, map[string]any{"status": "ok", "transaction": tx}, false)
		z.push(groupsTopic, data, true)
	case "stale":
		z.push(memberAnswer, map[string]any{"status": "ok", "transaction": tx}, false)
	case "error":
		z.push(memberAnswer, map[string]any{
			"status": "error", "error": "Group 'x' does not exist", "transaction": tx,
		}, false)
	case "break":
		z.push(memberAnswer, []byte("bad"), false)
	default:
	}
}

func field[T any](m map[string]any, key string) T {
	v, ok := m[key].(T)
	if !ok {
		panic(fmt.Sprintf("%s is %T", key, m[key]))
	}
	return v
}

// bind answers a bind request. Like Zigbee2MQTT it republishes bridge/devices
// before it answers. A partial bind names its first cluster as failed, and a
// short one leaves its last cluster out of both lists.
func (z *fakeZ2M) bind(body map[string]any) {
	tx := body["transaction"]
	sent := field[[]any](body, "clusters")
	done, failed := sent, []any{}
	switch z.bindMode {
	case "partial":
		done, failed = sent[1:], sent[:1]
	case "short":
		done = sent[:len(sent)-1]
	case "stale":
		z.push(bindAnswer, map[string]any{"status": "ok", "transaction": tx, "data": map[string]any{
			"clusters": sent, "failed": failed,
		}}, false)
		return
	case "error":
		z.push(bindAnswer, map[string]any{"status": "error", "error": "Failed to bind", "transaction": tx}, false)
		return
	case "break":
		z.push(bindAnswer, []byte("bad"), false)
		return
	case "ok":
	default:
		return
	}
	var devices []map[string]any
	json.Unmarshal([]byte(z.inventory), &devices)
	for _, d := range devices {
		if d["ieee_address"] != body["from"] {
			continue
		}
		ep := field[map[string]any](field[map[string]any](d, "endpoints"),
			strconv.Itoa(int(field[float64](body, "from_endpoint"))))
		target := map[string]any{"type": "group", "id": body["to"]}
		if to, ok := body["to_endpoint"]; ok {
			target = map[string]any{"type": "endpoint", "ieee_address": body["to"], "endpoint": to}
		}
		for _, c := range done {
			ep["bindings"] = append(field[[]any](ep, "bindings"), map[string]any{"cluster": c, "target": target})
		}
	}
	data, _ := json.Marshal(devices)
	z.inventory = string(data)
	z.push(devicesTopic, data, true)
	z.push(bindAnswer, map[string]any{"status": "ok", "transaction": tx, "data": map[string]any{
		"clusters": done, "failed": failed,
	}}, false)
}

var quick = Timeouts{
	Sync: 5 * time.Second, Set: 5 * time.Second, Get: 5 * time.Second,
	Reporting: 5 * time.Second, Member: 5 * time.Second, Bind: 5 * time.Second, Inventory: 5 * time.Second,
}

const settings = `
rules:
  - match: {model: DIM-1}
    settings: {rampRate: 10, mode: Dimmer}
  - match: {name: hall/dimmer}
    settings: {rampRate: 20, limit: 6}
    reporting:
      - {endpoint: 1, cluster: haElectricalMeasurement, attribute: activePower, min: 1, max: 65000, change: 10}
`

func openSession(t *testing.T, z *fakeZ2M) *Session {
	t.Helper()
	s, err := Open(t.Context(), z, z.in, quick)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func options(t *testing.T, text string) (*Options, *bytes.Buffer) {
	t.Helper()
	out := new(bytes.Buffer)
	return &Options{Config: config(t, text), Yes: true, Out: out, Timeouts: quick}, out
}

func TestCheck(t *testing.T) {
	t.Parallel()
	s := openSession(t, newFake())
	o, out := options(t, settings)
	clean, err := Check(s, o)
	if err != nil || clean {
		t.Fatal(clean, err)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 10 || lines[0] != "note: rule 1: skipped attic/dimmer, which is disabled" ||
		lines[1] != "note: rule 1: skipped garage/dimmer, which is not interviewed" ||
		lines[9] != "Reporting is compared with Zigbee2MQTT's record of it, not read from the devices." {
		t.Fatalf("got:\n%s", out)
	}
	want := [][]string{
		{"DEVICE", "KEY", "DESIRED", "ACTUAL", "STATUS", "RULE"},
		{"hall/dimmer", "mode", "Dimmer", "Dimmer", "ok", "rule 1"},
		{"hall/dimmer", "rampRate", "20", "10", "drift", "rule 2"},
		{"hall/dimmer", "limit", "6", "5", "drift", "rule 2"},
		{
			"hall/dimmer", "reporting 1/haElectricalMeasurement.activePower", "min 1 max 65000 change 10",
			"min 10 max 65000 change 50", "drift", "rule 2",
		},
		{"hall/second", "mode", "Dimmer", "On/Off", "drift", "rule 1"},
		{"hall/second", "rampRate", "10", "10", "ok", "rule 1"},
	}
	columns := regexp.MustCompile(`\S+( \S+)*`).FindAllStringIndex(lines[2], -1)
	for i, row := range want {
		cells := regexp.MustCompile(`\S+( \S+)*`).FindAllStringIndex(lines[2+i], -1)
		for j, cell := range cells {
			if cell[0] != columns[j][0] || lines[2+i][cell[0]:cell[1]] != row[j] {
				t.Fatalf("row %d:\n%s", i, out)
			}
		}
		if len(cells) != len(row) {
			t.Fatalf("row %d:\n%s", i, out)
		}
	}
	o, out = options(t, "rules: [{match: {name: hall/second}, settings: {rampRate: 10}}]")
	if clean, err = Check(s, o); err != nil || !clean || strings.Contains(out.String(), "Reporting") {
		t.Fatal(clean, err, out)
	}
	o.Out = failingWriter{}
	if _, err = Check(s, o); !errors.Is(err, errDenied) {
		t.Fatal(err)
	}
	o, _ = options(t, "rules: [{match: {name: nowhere}, settings: {a: 1}}]")
	if _, err = Check(s, o); !errors.Is(err, ErrPlan) {
		t.Fatal(err)
	}
	o, _ = options(t, settings)
	o.Device = "hall/dimer"
	if _, err = Check(s, o); !errors.Is(err, ErrPlan) || !strings.Contains(err.Error(), `-device "hall/dimer"`) {
		t.Fatal(err)
	}
	if _, err = Apply(t.Context(), s, o); !errors.Is(err, ErrPlan) {
		t.Fatal(err)
	}
	s.handle(Packet{root + "hall/second", []byte("{"), true})
	if _, err = Check(s, o); err == nil || !strings.Contains(err.Error(), "hall/second") {
		t.Fatal(err)
	}
	s.handle(Packet{devicesTopic, []byte("bad"), true})
	if _, err = Check(s, o); err == nil {
		t.Fatal("broken inventory accepted")
	}
}

func TestBridgeState(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		payload string
		want    error
	}{
		"offline": {`{"state":"offline"}`, errOffline},
		"other":   {`{"state":"starting"}`, errOffline},
		"absent":  {"", errNoBridge},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			z := newFake()
			z.bridge = tc.payload
			s := openSession(t, z)
			o, out := options(t, settings)
			if _, err := Check(s, o); !errors.Is(err, tc.want) {
				t.Fatal(err)
			}
			if _, err := Apply(t.Context(), s, o); !errors.Is(err, tc.want) {
				t.Fatal(err)
			}
			z.mu.Lock()
			defer z.mu.Unlock()
			if out.Len() != 0 || len(z.published) != 1 {
				t.Fatal(out, z.published)
			}
		})
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errDenied }

func TestApply(t *testing.T) {
	t.Parallel()
	z := newFake()
	s := openSession(t, z)
	o, out := options(t, settings)
	o.Pace = time.Millisecond
	clean, err := Apply(t.Context(), s, o)
	if err != nil || !clean {
		t.Fatal(clean, err, out)
	}
	for _, line := range []string{
		"1/4 hall/dimmer rampRate: set; Zigbee2MQTT's state shows 20\n",
		"2/4 hall/dimmer limit: set\n",
		"3/4 hall/second mode: set; Zigbee2MQTT's state shows Dimmer\n",
		"4/4 hall/dimmer reporting 1/haElectricalMeasurement.activePower: confirmed\n",
	} {
		if !strings.Contains(out.String(), line) {
			t.Fatalf("missing %q in:\n%s", line, out)
		}
	}
	z.mu.Lock()
	published := strings.Join(z.published, "\n")
	z.mu.Unlock()
	for _, want := range []string{
		`zigbee2mqtt/0x01/set {"rampRate":20}`,
		`zigbee2mqtt/0x01/get {"rampRate":""}`,
		`zigbee2mqtt/0x01/set {"limit":6}`,
		`zigbee2mqtt/bridge/request/device/reporting/configure {"attribute":"activePower",` +
			`"cluster":"haElectricalMeasurement","endpoint":1,"id":"0x01","maximum_report_interval":65000,` +
			`"minimum_report_interval":1,"reportable_change":10,"transaction":"`,
	} {
		if !strings.Contains(published, want) {
			t.Fatalf("missing %q in:\n%s", want, published)
		}
	}
	if strings.Contains(published, "0x01/get {\"limit\"") {
		t.Fatal("read back a value that cannot be read")
	}
	out.Reset()
	if clean, err = Apply(t.Context(), s, o); err != nil || !clean || out.String() != "note: rule 1: skipped "+
		"attic/dimmer, which is disabled\nnote: rule 1: skipped garage/dimmer, which is not interviewed\n"+
		"Nothing to change.\n" {
		t.Fatal(clean, err, out)
	}
}

const unboundReporting = `rules: [{match: {name: hall/dimmer}, reporting: [{endpoint: 1,
  cluster: haElectricalMeasurement, attribute: activePower, min: 10, max: 65000, change: 50}]}]`

func unbindDimmer(z *fakeZ2M) {
	z.inventory = strings.Replace(inventory, coordinatorBindings, `"bindings": []`, 1)
}

func TestApplyBindsCoordinator(t *testing.T) {
	t.Parallel()
	z := newFake()
	unbindDimmer(z)
	s := openSession(t, z)
	o, out := options(t, unboundReporting)
	clean, err := Apply(t.Context(), s, o)
	if err != nil || !clean || !strings.Contains(out.String(),
		"1/1 hall/dimmer reporting 1/haElectricalMeasurement.activePower: confirmed\n") {
		t.Fatal(clean, err, out)
	}
}

func TestApplyOutcomes(t *testing.T) {
	t.Parallel()
	const one = "rules: [{match: {name: hall/dimmer}, settings: {rampRate: 20}}]"
	const report = `rules: [{match: {name: hall/dimmer}, reporting: [{endpoint: 1, cluster: haElectricalMeasurement,
  attribute: activePower, min: 1, max: 65000, change: 10}]}]`
	for _, tc := range []struct {
		name, rules string
		setup       func(*fakeZ2M)
		expires     func(*Timeouts) *time.Duration
		want        string
	}{
		{
			"unconfirmed", one, func(z *fakeZ2M) { z.set = "silent" }, func(t *Timeouts) *time.Duration { return &t.Set },
			"unconfirmed: Zigbee2MQTT did not publish",
		},
		{
			"read timeout", one, func(z *fakeZ2M) { z.get = "silent" }, func(t *Timeouts) *time.Duration { return &t.Get },
			"set, but reading it back timed out",
		},
		{"read differs", one, func(z *fakeZ2M) { z.get = "wrong" }, nil, "set, but reads back 99"},
		{
			"no answer", report, func(z *fakeZ2M) { z.report = "silent" },
			func(t *Timeouts) *time.Duration { return &t.Reporting }, "failed: Zigbee2MQTT did not answer",
		},
		{"refused", report, func(z *fakeZ2M) { z.report = "error" }, nil, "failed: Device did not respond"},
		{
			"not recorded", report, func(z *fakeZ2M) { z.report = "stale" },
			func(t *Timeouts) *time.Duration { return &t.Inventory }, "unconfirmed: zigbee2mqtt/bridge/devices",
		},
		{
			"binding not recorded", unboundReporting, func(z *fakeZ2M) { unbindDimmer(z); z.report = "unbound" },
			func(t *Timeouts) *time.Duration { return &t.Inventory }, "unconfirmed: zigbee2mqtt/bridge/devices",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			z := newFake()
			tc.setup(z)
			s := openSession(t, z)
			o, out := options(t, tc.rules)
			if tc.expires != nil {
				*tc.expires(&o.Timeouts) = 50 * time.Millisecond
			}
			clean, err := Apply(t.Context(), s, o)
			if err != nil || clean || !strings.Contains(out.String(), ": "+tc.want) {
				t.Fatal(clean, err, out)
			}
		})
	}
}

func TestApplyBetweenSteps(t *testing.T) {
	t.Parallel()
	const two = "rules: [{match: {model: DIM-1}, settings: {rampRate: 30}}]"
	for _, tc := range []struct {
		name  string
		hook  func(*Session)
		want  string
		fails error
		clean bool
	}{
		{"already ok", func(s *Session) {
			s.handle(Packet{root + "hall/second", []byte(`{"rampRate": 30}`), true})
		}, "2/2 hall/second rampRate: already ok\n", nil, true},
		{"removed", func(s *Session) {
			s.handle(Packet{devicesTopic, []byte("[" + dimmer("hall/dimmer", "0x01", "") + "]"), true})
		}, "2/2 hall/second rampRate: not written: no longer planned\n", nil, false},
		{"busy", func(s *Session) {
			s.handle(Packet{root + "hall/second", []byte(`{"update": {"state": "updating"}}`), true})
		}, "2/2 hall/second rampRate: not written: a firmware update is in progress or queued\n", nil, true},
		{"unreadable", func(s *Session) {
			s.handle(Packet{root + "hall/second", nil, true})
		}, "2/2 hall/second rampRate: not written: no state from the device\n", nil, false},
		{"unplannable", func(s *Session) {
			s.handle(Packet{devicesTopic, []byte("[]"), true})
		}, "", ErrPlan, false},
		{"offline", func(s *Session) {
			s.handle(Packet{bridgeTopic, []byte(`{"state":"offline"}`), false})
		}, "1/2 hall/dimmer rampRate: set; Zigbee2MQTT's state shows 30\n", errOffline, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			z := newFake()
			s := openSession(t, z)
			var once sync.Once
			z.beforeSet = func() { once.Do(func() { tc.hook(s) }) }
			o, out := options(t, two)
			clean, err := Apply(t.Context(), s, o)
			if clean != tc.clean || !errors.Is(err, tc.fails) ||
				(tc.want != "" && !strings.Contains(out.String(), tc.want)) {
				t.Fatal(clean, err, out)
			}
		})
	}
}

func TestApplyBusy(t *testing.T) {
	t.Parallel()
	z := newFake()
	z.states["hall/second"]["update"] = map[string]any{"state": "scheduled"}
	s := openSession(t, z)
	o, out := options(t, "rules: [{match: {model: DIM-1}, settings: {rampRate: 30}}]")
	o.Yes, o.Prompt = false, strings.NewReader("y\n")
	clean, err := Apply(t.Context(), s, o)
	want := "note: hall/second has a firmware update in progress or queued, so nothing is written to it\n" +
		"Apply 1 changes? [y/N] 1/1 hall/dimmer rampRate: set; Zigbee2MQTT's state shows 30\n"
	if err != nil || !clean || !strings.Contains(out.String(), want) || strings.Contains(out.String(), "2/") {
		t.Fatal(clean, err, out)
	}
}

func TestApplyConfirmedWrites(t *testing.T) {
	t.Parallel()
	z := newFake()
	z.states["hall/second"]["update"] = map[string]any{"state": "updating"}
	s := openSession(t, z)
	o, out := options(t, "rules: [{match: {model: DIM-1}, settings: {rampRate: 30}}]")
	o.Yes, o.Prompt = false, promptFunc(func() (string, error) {
		s.handle(Packet{root + "hall/second", []byte(`{"rampRate": 15, "update": {"state": "updating"}}`), true})
		return "y\n", nil
	})
	clean, err := Apply(t.Context(), s, o)
	if err != nil || !clean || !strings.Contains(out.String(), "1/1 hall/dimmer rampRate: set") {
		t.Fatal(clean, err, out)
	}
}

func TestApplyNothingWritable(t *testing.T) {
	t.Parallel()
	z := newFake()
	z.states["hall/second"]["update"] = map[string]any{"state": "updating"}
	s := openSession(t, z)
	o, out := options(t, "rules: [{match: {name: hall/second}, settings: {rampRate: 30}}]")
	o.Yes = false
	clean, err := Apply(t.Context(), s, o)
	if err != nil || !clean || !strings.HasSuffix(out.String(), "so nothing is written to it\n"+
		"Nothing can be written now.\n") {
		t.Fatal(clean, err, out)
	}
	o.Out = failOn("Nothing can be written")
	if clean, err = Apply(t.Context(), s, o); clean || !errors.Is(err, errDenied) ||
		strings.Count(err.Error(), errDenied.Error()) != 1 {
		t.Fatal(clean, err)
	}
}

func TestApplyBusyAndUnreadable(t *testing.T) {
	t.Parallel()
	z := newFake()
	delete(z.states, "hall/dimmer")
	z.states["hall/second"]["update"] = map[string]any{"state": "updating"}
	s := openSession(t, z)
	o, out := options(t, "rules: [{match: {model: DIM-1}, settings: {rampRate: 30}}]")
	clean, err := Apply(t.Context(), s, o)
	if err != nil || clean || !strings.HasSuffix(out.String(), "note: hall/dimmer has no retained state, so its "+
		"settings are not written\nnote: hall/second has a firmware update in progress or queued, so nothing is "+
		"written to it\nNothing can be written now.\n") {
		t.Fatal(clean, err, out)
	}
}

func TestApplyUnreadable(t *testing.T) {
	t.Parallel()
	z := newFake()
	delete(z.states, "hall/dimmer")
	s := openSession(t, z)
	o, out := options(t, `rules: [{match: {name: hall/dimmer}, settings: {lock: true}, reporting: [{endpoint: 1,
  cluster: haElectricalMeasurement, attribute: activePower, min: 1, max: 65000, change: 10}]}]`)
	clean, err := Apply(t.Context(), s, o)
	if err != nil || clean || !strings.Contains(out.String(), "note: hall/dimmer has no retained state, so its "+
		"settings are not written\n1/1 hall/dimmer reporting 1/haElectricalMeasurement.activePower: confirmed\n") {
		t.Fatal(clean, err, out)
	}
}

func TestApplyFailures(t *testing.T) {
	t.Parallel()
	const one = "rules: [{match: {name: hall/dimmer}, settings: {rampRate: 20}}]"
	const report = `rules: [{match: {name: hall/dimmer}, reporting: [{endpoint: 1, cluster: genOnOff,
  attribute: onOff, min: 0, max: 300}]}]`
	for _, tc := range []struct {
		name, rules string
		setup       func(*fakeZ2M)
	}{
		{"set refused", one, func(z *fakeZ2M) { z.failOn = "/set" }},
		{"get refused", one, func(z *fakeZ2M) { z.failOn = "/get" }},
		{"set breaks", one, func(z *fakeZ2M) { z.set = "break" }},
		{"get breaks", one, func(z *fakeZ2M) { z.get = "break" }},
		{"report refused", report, func(z *fakeZ2M) { z.failOn = "configure" }},
		{"report breaks", report, func(z *fakeZ2M) { z.report = "break" }},
		{"plan fails", "rules: [{match: {name: nowhere}, settings: {a: 1}}]", func(*fakeZ2M) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			z := newFake()
			tc.setup(z)
			s := openSession(t, z)
			o, out := options(t, tc.rules)
			if clean, err := Apply(t.Context(), s, o); err == nil || clean {
				t.Fatal(clean, err, out)
			}
		})
	}
}

type failOn string

func (f failOn) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(f)) {
		return 0, errDenied
	}
	return len(p), nil
}

func TestApplyStopsWhenOutputFails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		out    io.Writer
		writes int
	}{{failingWriter{}, 0}, {failOn("1/2"), 1}} {
		z := newFake()
		s := openSession(t, z)
		o, _ := options(t, "rules: [{match: {model: DIM-1}, settings: {rampRate: 30}}]")
		o.Pace, o.Out = time.Millisecond, tc.out
		clean, err := Apply(t.Context(), s, o)
		z.mu.Lock()
		writes := strings.Count(strings.Join(z.published, "\n"), "/set ")
		z.mu.Unlock()
		if clean || !errors.Is(err, errDenied) || writes != tc.writes {
			t.Errorf("%T: %v %v %d writes", tc.out, clean, err, writes)
		}
	}
}

type promptFunc func() (string, error)

func (f promptFunc) Read(p []byte) (int, error) {
	line, err := f()
	return copy(p, line), err
}

func TestApplyConfirmation(t *testing.T) {
	t.Parallel()
	const one = "rules: [{match: {name: hall/dimmer}, settings: {rampRate: 20}}]"
	answer := func(line string, err error) func(*Session) io.Reader {
		return func(*Session) io.Reader { return promptFunc(func() (string, error) { return line, err }) }
	}
	for _, tc := range []struct {
		name   string
		prompt func(*Session) io.Reader
		clean  bool
		fails  error
		want   string
	}{
		{"yes", answer("y\n", nil), true, nil, "Apply 1 changes? [y/N] 1/1 hall/dimmer rampRate: set"},
		{"no", answer("n\n", nil), false, nil, "Apply 1 changes? [y/N] Nothing applied."},
		{"end of input", answer("", io.EOF), false, nil, "Nothing applied."},
		{"read error", answer("", errDenied), false, errDenied, ""},
		{"no terminal", func(*Session) io.Reader { return nil }, false, errNoPrompt, ""},
		{"changed", func(s *Session) io.Reader {
			return promptFunc(func() (string, error) {
				s.handle(Packet{root + "hall/dimmer", []byte(`{"rampRate": 15}`), true})
				return "yes\n", nil
			})
		}, false, errChanged, ""},
		{"unplannable", func(s *Session) io.Reader {
			return promptFunc(func() (string, error) {
				s.handle(Packet{devicesTopic, []byte("[]"), true})
				return "y\n", nil
			})
		}, false, ErrPlan, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := openSession(t, newFake())
			o, out := options(t, one)
			o.Yes, o.Prompt = false, tc.prompt(s)
			clean, err := Apply(t.Context(), s, o)
			if clean != tc.clean || !errors.Is(err, tc.fails) || !strings.Contains(out.String(), tc.want) {
				t.Fatal(clean, err, out)
			}
		})
	}
}

func TestApplyCanceled(t *testing.T) {
	t.Parallel()
	s := openSession(t, newFake())
	o, _ := options(t, "rules: [{match: {name: hall/dimmer}, settings: {rampRate: 20}}]")
	ctx, cancel := context.WithCancel(t.Context())
	reader, writer := io.Pipe()
	defer writer.Close()
	o.Yes, o.Prompt = false, reader
	o.Out = cancelOn{"[y/N]", cancel}
	if _, err := Apply(ctx, s, o); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	ctx, cancel = context.WithCancel(t.Context())
	o, _ = options(t, "rules: [{match: {model: DIM-1}, settings: {rampRate: 30}}]")
	o.Pace, o.Out = time.Hour, cancelOn{"1/2", cancel}
	if _, err := Apply(ctx, s, o); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

type cancelOn struct {
	text   string
	cancel context.CancelFunc
}

func (c cancelOn) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(c.text)) {
		c.cancel()
	}
	return len(p), nil
}
