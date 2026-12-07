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
	"strings"
	"testing"
)

const dimmerExposes = `[
	{"type": "light", "features": [
		{"type": "binary", "name": "state", "property": "state", "access": 7, "value_on": "ON", "value_off": "OFF"},
		{"type": "numeric", "name": "brightness", "property": "brightness", "access": 7, "value_min": 0, "value_max": 254}
	]},
	{"type": "switch", "endpoint": "l1", "features": [
		{"type": "binary", "name": "state", "endpoint": "l1", "property": "state_l1", "access": 7,
			"value_on": "ON", "value_off": "OFF"}
	]},
	{"type": "numeric", "property": "rampRate", "access": 7, "value_min": 0, "value_max": 127, "value_step": 1},
	{"type": "numeric", "property": "level", "access": 7, "value_min": 1, "value_max": 10, "value_step": 0.5,
		"presets": [{"name": "off", "value": 255}]},
	{"type": "numeric", "property": "limit", "access": 3},
	{"type": "enum", "property": "mode", "access": 7, "values": ["Dimmer", "On/Off"]},
	{"type": "binary", "property": "lock", "access": 7, "value_on": true, "value_off": false},
	{"type": "numeric", "property": "power", "access": 5},
	{"type": "composite", "property": "config", "access": 7, "features": [
		{"type": "numeric", "property": "inner", "access": 7}
	]},
	{"type": "text", "property": "label", "access": 7}
]`

const reporting = `{"cluster": "haElectricalMeasurement", "attribute": "activePower",
	"minimum_report_interval": 10, "maximum_report_interval": 65000, "reportable_change": 50}`

const coordinatorBindings = `"bindings": [
	{"cluster": "haElectricalMeasurement", "target": {"type": "endpoint", "ieee_address": "0x00", "endpoint": 1}},
	{"cluster": "genOnOff", "target": {"type": "endpoint", "ieee_address": "0x00", "endpoint": 1}}]`

func dimmer(name, address, extra string) string {
	if !strings.Contains(extra, "interview_state") {
		extra += `"interview_state": "SUCCESSFUL",`
	}
	return `{"friendly_name": "` + name + `", "ieee_address": "` + address + `", "type": "Router",
		"power_source": "Mains (single phase)", "supported": true, ` + extra + `
		"definition": {"model": "DIM-1", "vendor": "Acme", "exposes": ` + dimmerExposes + `},
		"endpoints": {"1": {"clusters": {"input": ["genOnOff", "haElectricalMeasurement"]}, ` + coordinatorBindings + `,
			"configured_reportings": [` + reporting + `,
				{"cluster": "genOnOff", "attribute": "onOff", "minimum_report_interval": 0,
					"maximum_report_interval": 65000}]}}}`
}

var inventory = `[
	{"friendly_name": "Coordinator", "ieee_address": "0x00", "type": "Coordinator", "supported": true,
		"interview_state": "SUCCESSFUL", "definition": null, "endpoints": {}},
	` + dimmer("hall/dimmer", "0x01", "") + `,
	` + dimmer("hall/second", "0x02", "") + `,
	` + dimmer("attic/dimmer", "0x03", `"disabled": true,`) + `,
	` + dimmer("garage/dimmer", "0x04", `"interview_state": "IN_PROGRESS",`) + `,
	{"friendly_name": "hall/sensor", "ieee_address": "0x05", "type": "EndDevice", "power_source": "Battery",
		"supported": true, "interview_state": "SUCCESSFUL",
		"definition": {"model": "SENSOR", "vendor": "Acme", "exposes": []}, "endpoints": {}},
	{"friendly_name": "porch/unknown", "ieee_address": "0x06", "type": "Router", "supported": false,
		"interview_state": "SUCCESSFUL", "definition": null, "endpoints": {}}
]`

func devices(t *testing.T) Inventory {
	t.Helper()
	d, err := ParseDevices([]byte(inventory))
	if err != nil {
		t.Fatal(err)
	}
	return Inventory{Devices: d}
}

func config(t *testing.T, text string) *Config {
	t.Helper()
	c, err := Load(strings.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}
	return c
}
