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

func published(z *fakeZ2M) string {
	z.mu.Lock()
	defer z.mu.Unlock()
	return strings.Join(z.published, "\n")
}

func TestApplyResendSettingsAndReporting(t *testing.T) {
	t.Parallel()
	z := newFake()
	s := openSession(t, z)
	o, out := options(t, `rules: [{match: {name: hall/dimmer}, settings: {rampRate: 10}, reporting: [{endpoint: 1,
  cluster: haElectricalMeasurement, attribute: activePower, min: 10, max: 65000, change: 50}]}]`)
	if clean, err := Apply(t.Context(), s, o); err != nil || !clean || out.String() != "Nothing to change.\n" {
		t.Fatal(clean, err, out)
	}
	out.Reset()
	o.Resend = true
	clean, err := Apply(t.Context(), s, o)
	if err != nil || !clean || !strings.HasSuffix(out.String(), "note: -resend writes 2 that are ok again\n"+
		"1/2 hall/dimmer rampRate: set; Zigbee2MQTT's state shows 10\n"+
		"2/2 hall/dimmer reporting 1/haElectricalMeasurement.activePower: confirmed\n") {
		t.Fatal(clean, err, out)
	}
	sent := published(z)
	if !strings.Contains(sent, `zigbee2mqtt/0x01/set {"rampRate":10}`) ||
		!strings.Contains(sent, reportingTopic+` {"attribute":"activePower",`) {
		t.Fatal(sent)
	}
	out.Reset()
	if clean, err = Check(s, o); err != nil || !clean {
		t.Fatal(clean, err, out)
	}
}

func TestApplyResendMembers(t *testing.T) {
	t.Parallel()
	z := newFake()
	z.groups = simpleGroups
	s := openSession(t, z)
	o, out := options(t, hallGroup)
	o.Resend = true
	clean, err := Apply(t.Context(), s, o)
	if err != nil || !clean ||
		!strings.Contains(out.String(), "1/2 hall/dimmer member 1 of hall/lights: confirmed\n") ||
		!strings.HasSuffix(out.String(), "2/2 hall/second member 1 of hall/lights: confirmed\n") {
		t.Fatal(clean, err, out)
	}
	if sent := published(z); strings.Count(sent, memberTopic) != 2 {
		t.Fatal(sent)
	}
}

func TestApplyResendBinds(t *testing.T) {
	t.Parallel()
	z := newFake()
	z.inventory = bindDevices(binding("genOnOff", group(1))+","+binding("genLevelCtrl", group(1)),
		binding("genOnOff", toBulb))
	s := openSession(t, z)
	o, out := options(t, remoteRules)
	if clean, err := Apply(t.Context(), s, o); err != nil || !clean || out.String() != "Nothing to change.\n" {
		t.Fatal(clean, err, out)
	}
	out.Reset()
	o.Resend = true
	clean, err := Apply(t.Context(), s, o)
	if err != nil || !clean ||
		!strings.Contains(out.String(), "1/2 hall/remote bind 1 to group hall/lights: confirmed\n") ||
		!strings.HasSuffix(out.String(), "2/2 hall/remote bind 2 to hall/bulb 11: confirmed\n") {
		t.Fatal(clean, err, out)
	}
	sent := publishedBinds(z)
	if len(sent) != 2 ||
		!strings.Contains(sent[0], `{"clusters":["genLevelCtrl","genOnOff"],"from":"0x08","from_endpoint":1,"to":1,`) ||
		!strings.Contains(sent[1], `{"clusters":["genOnOff"],"from":"0x08","from_endpoint":2,"to":"0x09",`) {
		t.Fatal(sent)
	}
}

func TestApplyResendPartialBind(t *testing.T) {
	t.Parallel()
	z := newFake()
	z.inventory = bindDevices(binding("genOnOff", group(1)), binding("genOnOff", toBulb))
	s := openSession(t, z)
	o, out := options(t, remoteRules)
	o.Resend = true
	z.bindMode = "short"
	clean, err := Apply(t.Context(), s, o)
	if err != nil || clean ||
		!strings.Contains(out.String(), "1/2 hall/remote bind 1 to group hall/lights: failed: "+
			"Zigbee2MQTT did not bind genOnOff\n") {
		t.Fatal(clean, err, out)
	}
}

func TestApplyResendSkipsBlockedBind(t *testing.T) {
	t.Parallel()
	const attic = `{"type": "endpoint", "ieee_address": "0x03", "endpoint": 1}`
	z := newFake()
	z.inventory = bindDevices("", binding("genOnOff", attic))
	s := openSession(t, z)
	o, out := options(t, "rules: [{match: {name: hall/remote}, binds: [{endpoint: 2, "+
		"to: {device: attic/dimmer, endpoint: 1}, clusters: [genOnOff]}]}]")
	o.Resend = true
	clean, err := Apply(t.Context(), s, o)
	if err != nil || !clean || !strings.HasSuffix(out.String(), "Nothing to change.\n") || len(publishedBinds(z)) != 0 {
		t.Fatal(clean, err, out)
	}
}

func TestApplyResendAsksFirst(t *testing.T) {
	t.Parallel()
	z := newFake()
	s := openSession(t, z)
	o, out := options(t, `rules: [{match: {name: hall/dimmer}, reporting: [{endpoint: 1,
  cluster: haElectricalMeasurement, attribute: activePower, min: 10, max: 65000, change: 50}]}]`)
	o.Resend, o.Yes, o.Prompt = true, false, strings.NewReader("y\n")
	clean, err := Apply(t.Context(), s, o)
	if err != nil || !clean ||
		!strings.Contains(out.String(),
			"Apply 1 changes? [y/N] 1/1 hall/dimmer reporting 1/haElectricalMeasurement.activePower: confirmed\n") {
		t.Fatal(clean, err, out)
	}
}
