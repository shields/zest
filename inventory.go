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
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

const (
	typeGroup       = "group"
	typeCoordinator = "Coordinator"
)

func (inv Inventory) deviceAt(address string) *Device {
	i := slices.IndexFunc(inv.Devices, func(d Device) bool { return strings.EqualFold(d.Address, address) })
	if i < 0 {
		return nil
	}
	return &inv.Devices[i]
}

// Expose access bits from Zigbee2MQTT's exposes.
const (
	accessState = 0b001
	accessSet   = 0b010
	accessGet   = 0b100
)

// specificTypes group features that are top-level payload keys themselves,
// unlike a composite's or a list's, which nest under the parent's property.
var specificTypes = []string{"light", "switch", "fan", "cover", "lock", "climate"}

// Device is one entry of the retained zigbee2mqtt/bridge/devices inventory.
type Device struct {
	Name           string              `json:"friendly_name"`
	Address        string              `json:"ieee_address"`
	Type           string              `json:"type"`
	Power          string              `json:"power_source"`
	Disabled       bool                `json:"disabled"`
	Supported      bool                `json:"supported"`
	InterviewState string              `json:"interview_state"`
	Definition     *Definition         `json:"definition"`
	Endpoints      map[string]Endpoint `json:"endpoints"`
}

// Definition is the converter definition Zigbee2MQTT matched to a device.
type Definition struct {
	Model   string   `json:"model"`
	Vendor  string   `json:"vendor"`
	Exposes []Expose `json:"exposes"`
}

// Expose describes one feature, possibly with nested features.
type Expose struct {
	Type     string   `json:"type"`
	Name     string   `json:"name"`
	Property string   `json:"property"`
	Access   int      `json:"access"`
	Min      *float64 `json:"value_min"`
	Max      *float64 `json:"value_max"`
	Step     *float64 `json:"value_step"`
	Values   []any    `json:"values"`
	On       any      `json:"value_on"`
	Off      any      `json:"value_off"`
	Presets  Presets  `json:"presets"`
	Features []Expose `json:"features"`
}

// Preset is a named value a numeric expose accepts beyond its range.
type Preset struct {
	Value any `json:"value"`
}

// Presets are an expose's presets. Zigbee2MQTT publishes an array, except for
// an expose that zigbee-herdsman-converters cloned for an endpoint, such as
// each light of a multi-light Ubisys LD6, which it publishes as an object keyed
// by index.
type Presets []Preset

// UnmarshalJSONFrom reads either shape.
func (p *Presets) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	if dec.PeekKind() != '{' {
		return json.UnmarshalDecode(dec, (*[]Preset)(p))
	}
	var byIndex map[string]Preset
	if err := json.UnmarshalDecode(dec, &byIndex); err != nil {
		return err
	}
	*p = slices.Collect(maps.Values(byIndex))
	return nil
}

// unmarshal decodes a payload from Zigbee2MQTT, whose encoder writes a lone
// surrogate as a \udXXX escape. JSON v2 rejects it unless invalid UTF-8 is
// allowed, and then reads it as U+FFFD.
func unmarshal(data []byte, v any) error {
	return json.Unmarshal(data, v, jsontext.AllowInvalidUTF8(true))
}

// Endpoint holds the clusters, bindings and reporting Zigbee2MQTT knows for an
// endpoint.
type Endpoint struct {
	Clusters  Clusters        `json:"clusters"`
	Bindings  []Binding       `json:"bindings"`
	Reporting []ReportingSeen `json:"configured_reportings"`
}

// Binding is an entry of an endpoint's binding table as Zigbee2MQTT recorded
// it. A binding to a device or the coordinator has the type "endpoint" and the
// device's address; one to a group has the type "group".
type Binding struct {
	Cluster string        `json:"cluster"`
	Target  BindingTarget `json:"target"`
}

// BindingTarget is where a binding sends a cluster's reports and commands.
type BindingTarget struct {
	Type     string `json:"type"`
	Address  string `json:"ieee_address"`
	Endpoint int    `json:"endpoint"`
	ID       int    `json:"id"`
}

// key names the target as DesiredBind.Target does.
func (t BindingTarget) key() string {
	if t.Type == typeGroup {
		return "group " + strconv.Itoa(t.ID)
	}
	return endpointKey(t.Address, t.Endpoint)
}

func endpointKey(address string, endpoint int) string {
	return strings.ToLower(address) + "/" + strconv.Itoa(endpoint)
}

// Clusters lists an endpoint's server (input) and client (output) clusters.
type Clusters struct {
	Input  []string `json:"input"`
	Output []string `json:"output"`
}

// ReportingSeen is a reporting entry as Zigbee2MQTT recorded it. The attribute
// is its name, or its number if the name is empty.
type ReportingSeen struct {
	Cluster   string `json:"cluster"`
	Attribute any    `json:"attribute"`
	Min       int    `json:"minimum_report_interval"`
	Max       int    `json:"maximum_report_interval"`
	Change    any    `json:"reportable_change"`
}

// ParseDevices decodes the retained bridge/devices payload.
func ParseDevices(data []byte) ([]Device, error) {
	var devices []Device
	if err := unmarshal(data, &devices); err != nil {
		return nil, fmt.Errorf("bridge/devices: %w", err)
	}
	return devices, nil
}

// Group is one entry of the retained zigbee2mqtt/bridge/groups payload.
type Group struct {
	ID      int      `json:"id"`
	Name    string   `json:"friendly_name"`
	Members []Member `json:"members"`
}

// Member is a device endpoint in a group.
type Member struct {
	Address  string `json:"ieee_address"`
	Endpoint int    `json:"endpoint"`
}

// has reports whether the endpoint of the device with the address is a member.
func (g *Group) has(address string, endpoint int) bool {
	return slices.ContainsFunc(g.Members, func(m Member) bool {
		return m.Endpoint == endpoint && strings.EqualFold(m.Address, address)
	})
}

// ParseGroups decodes the retained bridge/groups payload.
func ParseGroups(data []byte) ([]Group, error) {
	var groups []Group
	if err := unmarshal(data, &groups); err != nil {
		return nil, fmt.Errorf("bridge/groups: %w", err)
	}
	return groups, nil
}

// Inventory is what Zigbee2MQTT has published about its devices and groups.
// Groups are meaningful only if HaveGroups is set, since a file that declares
// no groups or bindings does not need them.
type Inventory struct {
	Devices    []Device
	Groups     []Group
	HaveGroups bool
}

// coordinatorAddress returns the address of the coordinator, or "" if the
// inventory lists none.
func coordinatorAddress(devices []Device) string {
	for _, d := range devices {
		if d.Type == typeCoordinator {
			return d.Address
		}
	}
	return ""
}

// ParseState decodes a device's state payload; an empty payload clears it.
func ParseState(data []byte) (map[string]any, error) {
	state := map[string]any{}
	if len(data) == 0 {
		return state, nil
	}
	if err := unmarshal(data, &state); err != nil {
		return nil, err
	}
	return state, nil
}

// properties indexes the payload keys a supported device exposes at the top
// level of its state. A composite's own key maps to the composite; its
// features are nested inside it, so they are not top-level keys.
func (d *Device) properties() map[string]Expose {
	out := map[string]Expose{}
	if d.Definition == nil {
		return out
	}
	var walk func([]Expose)
	walk = func(exposes []Expose) {
		for _, e := range exposes {
			if slices.Contains(specificTypes, e.Type) {
				walk(e.Features)
			} else if e.Property != "" {
				out[e.Property] = e
			}
		}
	}
	walk(d.Definition.Exposes)
	return out
}
