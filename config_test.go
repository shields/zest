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
	"slices"
	"strings"
	"testing"
	"testing/iotest"
)

func TestLoad(t *testing.T) {
	t.Parallel()
	c := config(t, `
rules:
  - name: dimmers
    match:
      model: DIM-1
      name: [hall/*]
    exclude: hall/second
    settings:
      rampRate: 10
      level: 2.5
      mode: Dimmer
      lock: true
    reporting:
      - endpoint: 1
        cluster: genOnOff
        attribute: onOff
        min: 0
        max: 300
`)
	r := c.Rules[0]
	if !slices.Equal(r.Match.Model, List{"DIM-1"}) || !slices.Equal(r.Match.Name, List{"hall/*"}) ||
		!slices.Equal(r.Exclude, List{"hall/second"}) || r.Settings["rampRate"] != 10 ||
		r.Settings["level"] != 2.5 || r.Reporting[0].Change != nil || r.Reporting[0].Max != 300 {
		t.Fatalf("%+v", r)
	}
	if !slices.Equal(c.reservedKeys(), defaultReserved) {
		t.Fatalf("default reserved %v", c.reservedKeys())
	}
	for text, want := range map[string]List{
		"reserved: []":              {},
		"reserved: ledColorWhenOn":  {"ledColorWhenOn"},
		"reserved: [state, effect]": {"state", "effect"},
	} {
		c := config(t, text+"\nrules: [{match: {model: m}, settings: {a: 1}}]")
		if !slices.Equal(c.Reserved, want) || !slices.Equal(c.reservedKeys(), slices.Concat(defaultReserved, want)) {
			t.Errorf("%s: %#v", text, c.reservedKeys())
		}
	}
}

func TestLoadErrors(t *testing.T) {
	t.Parallel()
	if _, err := Load(iotest.ErrReader(errDenied)); !errors.Is(err, errDenied) {
		t.Fatal(err)
	}
	for _, tc := range []struct{ text, want string }{
		{
			"rules: [",
			"did not find",
		},
		{
			"",
			"empty file",
		},
		{
			"rules: [{match: {model: m}, settings: {a: 1}}]\n---\nrules: []\n",
			"more than one YAML document",
		},
		{
			"rules: [{match: {model: m}, settings: {a: 1}}]\n---\n[\n",
			"did not find",
		},
		{
			"rule: []",
			"field rule not found",
		},
		{
			"rules: []",
			"no rules",
		},
		{
			"rules: [{match: {model: {a: b}}}]",
			"cannot unmarshal",
		},
		{
			"rules: [{settings: {a: 1}}]",
			"match needs a model or a name",
		},
		{
			"rules: [{match: {name: '['}, exclude: '[', settings: {a: 1}}]",
			`bad name pattern "["`,
		},
		{
			"rules: [{name: x, match: {model: m}}]",
			"rule 1 (x): no settings, reporting or binds",
		},
		{
			"rules: [{match: {model: m}, settings: {state: 'ON'}}]",
			"setting state is reserved",
		},
		{
			"{reserved: [ledColorWhenOn], rules: [{match: {model: m}, settings: {ledColorWhenOn: 1}}]}",
			"setting ledColorWhenOn is reserved",
		},
		{
			"{reserved: [state, ''], rules: [{match: {model: m}, settings: {a: 1}}]}",
			"reserved: empty key",
		},
		{
			"rules: [{match: {model: m}, settings: {a: .nan}}]",
			"a must be finite",
		},
		{
			"rules: [{match: {model: m}, settings: {a: [1]}}]",
			"must be a string, number or boolean",
		},
		{
			"rules: [{match: {model: m}, reporting: [{endpoint: 0, cluster: c, attribute: a}]}]",
			"endpoint must be 1 to 240",
		},
		{
			"rules: [{match: {model: m}, reporting: [{endpoint: 1}]}]",
			"needs a cluster and an attribute",
		},
		{
			"rules: [{match: {model: m}, reporting: [{endpoint: 1, cluster: c, attribute: 1234}]}]",
			"c.1234: the attribute must be a ZCL attribute name",
		},
		{
			"rules: [{match: {model: m}, reporting: [{endpoint: 1, cluster: c, attribute: !!binary //8=}]}]",
			"the attribute must be a ZCL attribute name",
		},
		{
			"rules: [{match: {model: m}, reporting: [{endpoint: 1, cluster: c, attribute: a, max: 65535}]}]",
			"intervals",
		},
		{
			"rules: [{match: {model: m}, reporting: [{endpoint: 1, cluster: c, attribute: a, min: 5, max: 4}]}]",
			"min is above max",
		},
		{
			"rules: [{match: {model: m}, reporting: [{endpoint: 1, cluster: c, attribute: a, change: -1}]}]",
			"change must be",
		},
		{
			"rules: [{match: {model: m}, reporting: [{endpoint: 1, cluster: c, attribute: a, change: .inf}]}]",
			"change must be",
		},
	} {
		_, err := Load(strings.NewReader(tc.text))
		if !errors.Is(err, ErrConfig) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", tc.text, err)
		}
	}
}
