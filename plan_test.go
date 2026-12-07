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
)

func TestResolve(t *testing.T) {
	t.Parallel()
	c := config(t, `
rules:
  - name: dimmers
    match: {model: DIM-1}
    settings: {rampRate: 10, mode: Dimmer, level: 255}
    reporting:
      - {endpoint: 1, cluster: genOnOff, attribute: onOff, min: 0, max: 300}
  - match: {name: hall/dimmer}
    settings: {rampRate: 20, limit: 5, lock: false, level: 2.5}
    reporting:
      - {endpoint: 1, cluster: genOnOff, attribute: onOff, min: 0, max: 600}
  - match: {name: "*/*"}
    exclude: [hall/second, hall/sensor, porch/*]
    settings: {mode: On/Off}
`)
	plan, notes, err := Resolve(c, devices(t), "")
	targets := plan.Targets
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(notes, []string{
		"dimmers: skipped attic/dimmer, which is disabled",
		"dimmers: skipped garage/dimmer, which is not interviewed",
		"rule 3: skipped attic/dimmer, which is disabled",
		"rule 3: skipped garage/dimmer, which is not interviewed",
	}) {
		t.Fatalf("%q", notes)
	}
	if len(targets) != 2 || targets[0].Device.Name != "hall/dimmer" || targets[1].Device.Name != "hall/second" {
		t.Fatalf("%+v", targets)
	}
	got := map[string]Setting{}
	for _, s := range targets[0].Settings {
		got[s.Key] = s
	}
	if got["rampRate"].Value != 20 || got["rampRate"].Rule != "rule 2" || got["mode"].Value != "On/Off" ||
		got["level"].Step != 0.5 || !got["level"].Readable || got["limit"].Readable || len(got) != 5 {
		t.Fatalf("%+v", got)
	}
	if r := targets[0].Reporting; len(r) != 1 || r[0].Max != 600 || r[0].Rule != "rule 2" {
		t.Fatalf("%+v", r)
	}
	if s := targets[1].Settings; len(s) != 3 {
		t.Fatalf("%+v", s)
	}
	onlyPlan, _, err := Resolve(c, devices(t), "hall/s*")
	only := onlyPlan.Targets
	if err != nil || len(only) != 1 || only[0].Device.Name != "hall/second" {
		t.Fatal(only, err)
	}
}

func TestResolveDevice(t *testing.T) {
	t.Parallel()
	c := config(t, "rules: [{match: {model: DIM-1}, settings: {rampRate: 10}}]")
	for pattern, want := range map[string]string{
		"hall/dimer":  `-device "hall/dimer" matches none of the devices the rules select`,
		"*":           `-device "*" matches none`,
		"hall/sensor": `-device "hall/sensor" matches none`,
		"[":           `bad device pattern "["`,
	} {
		_, _, err := Resolve(c, devices(t), pattern)
		if !errors.Is(err, ErrPlan) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", pattern, err)
		}
	}
}

func TestResolveProblems(t *testing.T) {
	t.Parallel()
	for settings, want := range map[string]string{
		"{missing: 1}":     "missing is not exposed",
		"{power: 1}":       "power is not both published and settable",
		"{rampRate: x}":    "rampRate must be a number",
		"{rampRate: 200}":  "rampRate must be within 0 to 127",
		"{rampRate: 1.5}":  "rampRate must be a multiple of 1",
		"{level: 2.25}":    "level must be a multiple of 0.5",
		"{limit: -1e9}":    "",
		"{mode: Fan}":      `mode must be one of "Dimmer", "On/Off"`,
		"{lock: 'ON'}":     "lock must be true or false",
		"{config: 1}":      "config is a composite, which zest does not set",
		"{label: x}":       "label is a text, which zest does not set",
		"{inner: 1}":       "inner is not exposed",
		"{rampRate: true}": "rampRate must be a number",
		"{state_l1: 'ON'}": "state_l1 is reserved",
	} {
		c := config(t, "rules: [{match: {name: hall/dimmer}, settings: "+settings+"}]")
		_, _, err := Resolve(c, devices(t), "")
		if want == "" {
			if err != nil {
				t.Errorf("%s: %v", settings, err)
			}
			continue
		}
		if !errors.Is(err, ErrPlan) || !strings.Contains(err.Error(), "rule 1: hall/dimmer: "+want) {
			t.Errorf("%s: %v", settings, err)
		}
	}
	for _, tc := range []struct{ reserved, setting, want string }{
		{"[]", "state_l1: 'ON'", "rule 1: hall/dimmer: state_l1 is reserved"},
		{"[rampRate]", "state_l1: 'ON'", "rule 1: hall/dimmer: state_l1 is reserved"},
		{"[lock]", "rampRate: 20", ""},
	} {
		c := config(t, "reserved: "+tc.reserved+"\nrules: [{match: {name: hall/dimmer}, settings: {"+tc.setting+"}}]")
		_, _, err := Resolve(c, devices(t), "")
		if (tc.want == "" && err != nil) || (tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want))) {
			t.Errorf("%+v: %v", tc, err)
		}
	}
	built := &Config{Rules: []Rule{{
		Match: Match{Name: List{"hall/dimmer"}}, Settings: map[string]any{"state_l1": "ON"},
	}}}
	if _, _, err := Resolve(built, devices(t), ""); err == nil || !strings.Contains(err.Error(), "state_l1 is reserved") {
		t.Errorf("a Config that did not come from Load: %v", err)
	}
	built = &Config{Reserved: List{"rampRate"}, Rules: []Rule{{
		Match: Match{Name: List{"hall/dimmer"}}, Settings: map[string]any{"rampRate": 20},
	}}}
	if _, _, err := Resolve(built, devices(t), ""); err == nil || !strings.Contains(err.Error(), "rampRate is reserved") {
		t.Errorf("a key added to reserved: %v", err)
	}
	for _, tc := range []struct{ rule, want string }{
		{"{match: {model: NONE}, settings: {a: 1}}", "rule 1: matches no device"},
		{"{match: {name: attic/dimmer}, settings: {a: 1}}", "rule 1: attic/dimmer is disabled"},
		{"{match: {name: hall/sensor}, settings: {a: 1}}", "hall/sensor is battery powered"},
		{"{match: {name: porch/unknown}, settings: {a: 1}}", "porch/unknown is not supported by Zigbee2MQTT"},
		{"{match: {name: Coordinator}, settings: {a: 1}}", "Coordinator is the coordinator"},
		{
			"{match: {name: hall/dimmer}, reporting: [{endpoint: 2, cluster: genOnOff, attribute: onOff}]}",
			"hall/dimmer: has no endpoint 2",
		},
		{
			"{match: {name: hall/dimmer}, reporting: [{endpoint: 1, cluster: genLevelCtrl, attribute: x}]}",
			"hall/dimmer: endpoint 1 has no genLevelCtrl server cluster",
		},
	} {
		_, _, err := Resolve(config(t, "rules: ["+tc.rule+"]"), devices(t), "")
		if !errors.Is(err, ErrPlan) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", tc.rule, err)
		}
	}
}

func TestCompare(t *testing.T) {
	t.Parallel()
	c := config(t, `
rules:
  - match: {model: DIM-1}
    settings: {rampRate: 10, mode: Dimmer, level: 2.5, lock: true}
    reporting:
      - {endpoint: 1, cluster: haElectricalMeasurement, attribute: activePower, min: 10, max: 65000, change: 50}
      - {endpoint: 1, cluster: genOnOff, attribute: onOff, min: 0, max: 65000}
      - {endpoint: 1, cluster: haElectricalMeasurement, attribute: rmsVoltage, min: 1, max: 600}
  - match: {name: hall/second}
    reporting:
      - {endpoint: 1, cluster: haElectricalMeasurement, attribute: activePower, min: 1, max: 65000, change: 10}
      - {endpoint: 1, cluster: genOnOff, attribute: onOff, min: 0, max: 300}
`)
	plan, _, err := Resolve(c, devices(t), "")
	if err != nil {
		t.Fatal(err)
	}
	items := Compare(plan, "0x00", map[string]map[string]any{
		"hall/dimmer": {"rampRate": 10.0, "mode": "On/Off", "level": 2.6},
	})
	got := make([]string, 0, len(items))
	for _, it := range items {
		got = append(got, fmt.Sprintf("%s %s %s %s %s", it.Device, it.Key, it.Desired, it.Actual, it.Status))
	}
	want := []string{
		"hall/dimmer level 2.5 2.6 ok",
		"hall/dimmer lock true - missing",
		"hall/dimmer mode Dimmer On/Off drift",
		"hall/dimmer rampRate 10 10 ok",
		"hall/dimmer reporting 1/haElectricalMeasurement.activePower min 10 max 65000 change 50 " +
			"min 10 max 65000 change 50 ok",
		"hall/dimmer reporting 1/genOnOff.onOff min 0 max 65000 min 0 max 65000 ok",
		"hall/dimmer reporting 1/haElectricalMeasurement.rmsVoltage min 1 max 600 - missing",
		"hall/second level 2.5 - unreadable",
		"hall/second lock true - unreadable",
		"hall/second mode Dimmer - unreadable",
		"hall/second rampRate 10 - unreadable",
		"hall/second reporting 1/haElectricalMeasurement.activePower min 1 max 65000 change 10 " +
			"min 10 max 65000 change 50 drift",
		"hall/second reporting 1/genOnOff.onOff min 0 max 300 min 0 max 65000 drift",
		"hall/second reporting 1/haElectricalMeasurement.rmsVoltage min 1 max 600 - missing",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got:\n%s", strings.Join(got, "\n"))
	}
}

func TestValues(t *testing.T) {
	t.Parallel()
	if format(true) != "true" || format("x") != "x" || format(2) != "2" || quote(1.5) != "1.5" ||
		bound(nil) != "any" || equal(1, "1", 0) || !equal("a", "a", 0) || equal(1.0, 1.4, 0.5) || !equal(1, 1.2, 0.5) {
		t.Fatal("value helpers")
	}
	if _, ok := number(nil); ok {
		t.Fatal("nil is a number")
	}
}

func TestParseDevicesPresets(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, presets string
		accepted      bool
	}{
		{"array", `[{"name": "previous", "value": 65535}]`, true},
		{"object", `{"0": {"name": "coolest", "value": 153}, "1": {"name": "previous", "value": 65535}}`, true},
		{"null", `null`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			devices, err := ParseDevices([]byte(`[{"friendly_name": "lights", "definition": {"exposes": [
				{"type": "light", "features": [{"type": "numeric", "property": "color_temp_startup_l1", "access": 7,
					"value_min": 153, "value_max": 500, "presets": ` + tc.presets + `}]}]}}]`))
			if err != nil {
				t.Fatal(err)
			}
			_, problem := validate(devices[0].properties(), defaultReserved, "color_temp_startup_l1", 65535)
			if (problem == "") != tc.accepted {
				t.Fatalf("problem %q", problem)
			}
		})
	}
	if _, err := ParseDevices([]byte(`[{"definition": {"exposes": [{"presets": {"0": 5}}]}}]`)); err == nil {
		t.Fatal("object of numbers accepted as presets")
	}
}

func TestLoneSurrogates(t *testing.T) {
	t.Parallel()
	devices, err := ParseDevices([]byte(`[{"friendly_name": "a\ud83db", "description": "\ude00"}]`))
	if err != nil || len(devices) != 1 || devices[0].Name != "a\uFFFDb" {
		t.Fatal(devices, err)
	}
	state, err := ParseState([]byte(`{"note": "\ud83d"}`))
	if err != nil || state["note"] != "\uFFFD" {
		t.Fatal(state, err)
	}
	s := openSession(t, newFake())
	s.handle(Packet{reportingAnswer, []byte(`{"status": "error", "error": "\ud83d", "transaction": "t"}`), false})
	if s.err != nil || s.responses["t"].Error != "\uFFFD" {
		t.Fatal(s.err, s.responses)
	}
}

const hueEndpoints = `"endpoints": {"11": {"clusters": {"input": ["genLevelCtrl"]}, "configured_reportings": []}}`

func unsupportedInventory(t *testing.T) []Device {
	t.Helper()
	d, err := ParseDevices([]byte(`[
		{"friendly_name": "kitchen/luminaire", "ieee_address": "0x10", "type": "Router", "supported": false,
			"interview_state": "SUCCESSFUL", "power_source": "Mains (single phase)",
			"definition": {"source": "generated", "model": "929004320201", "vendor": "Philips",
				"exposes": [{"type": "numeric", "property": "rampRate", "access": 7}]}, ` + hueEndpoints + `},
		{"friendly_name": "kitchen/bare", "ieee_address": "0x11", "type": "Router", "supported": false,
			"interview_state": "SUCCESSFUL", "power_source": "Mains (single phase)",
			"definition": null, ` + hueEndpoints + `},
		{"friendly_name": "kitchen/battery", "ieee_address": "0x12", "type": "EndDevice", "supported": false,
			"interview_state": "SUCCESSFUL", "power_source": "Battery",
			"definition": {"model": "929004320201", "exposes": []}, ` + hueEndpoints + `}
	]`))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestResolveUnsupported(t *testing.T) {
	t.Parallel()
	const level = "reporting: [{endpoint: 11, cluster: genLevelCtrl, attribute: currentLevel, " +
		"min: 1, max: 3600, change: 1}]"
	for _, tc := range []struct {
		name, rule, only string
		targets          []string
		reporting        int
		notes            []string
		problem          string
	}{
		{
			name: "reporting by model", rule: "{match: {model: 929004320201}, " + level + "}",
			targets: []string{"kitchen/luminaire"}, reporting: 1,
			notes: []string{"rule 1: skipped kitchen/battery, which is battery powered"},
		},
		{
			name:    "reporting by pattern reaches a device with no definition",
			rule:    "{match: {name: 'kitchen/*'}, " + level + "}",
			targets: []string{"kitchen/bare", "kitchen/luminaire"}, reporting: 1,
			notes: []string{"rule 1: skipped kitchen/battery, which is battery powered"},
		},
		{
			name: "reporting by exact name", rule: "{match: {name: kitchen/bare}, " + level + "}",
			targets: []string{"kitchen/bare"}, reporting: 1,
		},
		{
			name:    "settings skipped, reporting kept, by pattern",
			rule:    "{match: {name: 'kitchen/l*'}, settings: {rampRate: 5}, " + level + "}",
			targets: []string{"kitchen/luminaire"}, reporting: 1,
			notes: []string{"rule 1: skipped settings of kitchen/luminaire, which is not supported by Zigbee2MQTT"},
		},
		{
			name:    "settings with reporting on an exact name",
			rule:    "{match: {name: kitchen/luminaire}, settings: {rampRate: 5}, " + level + "}",
			problem: "rule 1: kitchen/luminaire is not supported by Zigbee2MQTT",
		},
		{
			name: "settings only, by pattern", rule: "{match: {name: 'kitchen/l*'}, settings: {rampRate: 5}}",
			notes:   []string{"rule 1: skipped kitchen/luminaire, which is not supported by Zigbee2MQTT"},
			problem: "rule 1: matches no device",
		},
		{
			name: "settings only, exact name", rule: "{match: {name: kitchen/bare}, settings: {rampRate: 5}}",
			problem: "rule 1: kitchen/bare is not supported by Zigbee2MQTT",
		},
		{
			name: "reporting the device lacks", rule: "{match: {name: kitchen/bare}, reporting: " +
				"[{endpoint: 1, cluster: genLevelCtrl, attribute: currentLevel, min: 1, max: 3600}]}",
			problem: "rule 1: kitchen/bare: has no endpoint 1",
		},
		{
			name: "an empty model matches no device without a definition", rule: "{match: {model: ''}, " + level + "}",
			problem: "rule 1: matches no device",
		},
		{
			name: "-device narrows the targets", rule: "{match: {name: 'kitchen/*'}, " + level + "}", only: "kitchen/bare",
			targets: []string{"kitchen/bare"}, reporting: 1,
			notes: []string{"rule 1: skipped kitchen/battery, which is battery powered"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			plan, notes, err := Resolve(config(t, "rules: ["+tc.rule+"]"), Inventory{Devices: unsupportedInventory(t)}, tc.only)
			targets := plan.Targets
			if tc.problem != "" {
				if !errors.Is(err, ErrPlan) || !strings.Contains(err.Error(), tc.problem) {
					t.Fatalf("%v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(notes, tc.notes) {
				t.Fatalf("notes %q", notes)
			}
			if tc.problem != "" {
				return
			}
			names := make([]string, 0, len(targets))
			for _, target := range targets {
				names = append(names, target.Device.Name)
				if len(target.Settings) != 0 || len(target.Reporting) != tc.reporting {
					t.Fatalf("%+v", target)
				}
			}
			if !slices.Equal(names, tc.targets) {
				t.Fatalf("targets %q", names)
			}
		})
	}
}

func TestResolveSupportedWithoutDefinition(t *testing.T) {
	t.Parallel()
	devices, err := ParseDevices([]byte(`[
		{"friendly_name": "hall/odd", "ieee_address": "0x20", "type": "Router", "supported": true,
			"interview_state": "SUCCESSFUL", "power_source": "Mains (single phase)",
			"definition": null, ` + hueEndpoints + `}
	]`))
	if err != nil {
		t.Fatal(err)
	}
	const rule = "rules: [{match: {name: 'hall/*'}, settings: {rampRate: 5}, " +
		"reporting: [{endpoint: 11, cluster: genLevelCtrl, attribute: currentLevel, min: 1, max: 3600}]}]"
	plan, notes, err := Resolve(config(t, rule), Inventory{Devices: devices}, "")
	if err != nil {
		t.Fatal(err)
	}
	targets := plan.Targets
	wantNotes := []string{"rule 1: skipped settings of hall/odd, which is not supported by Zigbee2MQTT"}
	if !slices.Equal(notes, wantNotes) {
		t.Fatalf("notes %q", notes)
	}
	if len(targets) != 1 || len(targets[0].Settings) != 0 || len(targets[0].Reporting) != 1 {
		t.Fatalf("%+v", targets)
	}
}

func TestCompareCoordinatorBinding(t *testing.T) {
	t.Parallel()
	c := config(t, `
rules:
  - match: {name: hall/dimmer}
    reporting:
      - {endpoint: 1, cluster: haElectricalMeasurement, attribute: activePower, min: 10, max: 65000, change: 50}
      - {endpoint: 1, cluster: genOnOff, attribute: onOff, min: 0, max: 300}
      - {endpoint: 1, cluster: haElectricalMeasurement, attribute: rmsVoltage, min: 1, max: 600}
`)
	const unbound = "activePower min 10 max 65000 change 50, not bound to the coordinator drift"
	for _, tc := range []struct {
		name, bindings, coordinator string
		want                        []string
	}{
		{"unbound", `"bindings": []`, "0x00", []string{
			unbound, "onOff min 0 max 65000, not bound to the coordinator drift", "rmsVoltage - missing",
		}},
		{
			"bound elsewhere", `"bindings": [
				{"cluster": "haElectricalMeasurement", "target": {"type": "endpoint", "ieee_address": "0x02", "endpoint": 1}},
				{"cluster": "genOnOff", "target": {"type": "group", "id": 7}}]`, "0x00",
			[]string{unbound, "onOff min 0 max 65000, not bound to the coordinator drift", "rmsVoltage - missing"},
		},
		{"address case", coordinatorBindings, "0X00", []string{
			"activePower min 10 max 65000 change 50 ok", "onOff min 0 max 65000 drift", "rmsVoltage - missing",
		}},
		{"no coordinator", coordinatorBindings, "", []string{
			unbound, "onOff min 0 max 65000, not bound to the coordinator drift", "rmsVoltage - missing",
		}},
		{
			"no coordinator, unaddressed binding", `"bindings": [
				{"cluster": "haElectricalMeasurement", "target": {"type": "endpoint", "endpoint": 1}}]`, "",
			[]string{unbound, "onOff min 0 max 65000, not bound to the coordinator drift", "rmsVoltage - missing"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			devices, err := ParseDevices([]byte(strings.Replace(inventory, coordinatorBindings, tc.bindings, 1)))
			if err != nil {
				t.Fatal(err)
			}
			plan, _, err := Resolve(c, Inventory{Devices: devices}, "")
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, it := range Compare(plan, tc.coordinator, nil) {
				_, attribute, _ := strings.Cut(it.Key, ".")
				got = append(got, fmt.Sprintf("%s %s %s", attribute, it.Actual, it.Status))
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("got:\n%s", strings.Join(got, "\n"))
			}
		})
	}
}
