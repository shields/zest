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

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"msrl.dev/zest"
)

const devices = `[{"friendly_name": "Coordinator", "ieee_address": "0x00", "type": "Coordinator",
	"supported": true, "interview_state": "SUCCESSFUL", "definition": null, "endpoints": {}},
	{"friendly_name": "hall/dimmer", "ieee_address": "0x01", "type": "Router",
	"power_source": "Mains (single phase)", "supported": true, "interview_state": "SUCCESSFUL",
	"definition": {"model": "DIM-1", "vendor": "Acme", "exposes": [
		{"type": "numeric", "property": "rampRate", "access": 3, "value_min": 0, "value_max": 127}
	]}, "endpoints": {"1": {"clusters": {"input": ["genOnOff"], "output": []},
		"bindings": [{"cluster": "genOnOff", "target": {"type": "endpoint", "ieee_address": "0x00", "endpoint": 1}}],
		"configured_reportings": [{"cluster": "genOnOff", "attribute": "onOff",
			"minimum_report_interval": 0, "maximum_report_interval": 3600}]}}}]`

// fakeBridge replays an inventory and one state, answers the fence, echoes
// every /set, and answers every reporting request ok.
type fakeBridge struct {
	in      chan zest.Packet
	state   string
	offline bool
	subErr  error
}

func (f *fakeBridge) Subscribe(context.Context, []string) error {
	status := `{"state":"online"}`
	if f.offline {
		status = `{"state":"offline"}`
	}
	f.in <- zest.Packet{Topic: "zigbee2mqtt/bridge/state", Payload: []byte(status), Retain: true}
	f.in <- zest.Packet{Topic: "zigbee2mqtt/bridge/devices", Payload: []byte(devices), Retain: true}
	f.in <- zest.Packet{Topic: "zigbee2mqtt/hall/dimmer", Payload: []byte(f.state), Retain: true}
	return f.subErr
}

func (f *fakeBridge) Publish(_ context.Context, topic string, data []byte, _ bool) error {
	switch {
	case topic == "zest/sync":
		f.in <- zest.Packet{Topic: topic, Payload: data}
	case strings.HasSuffix(topic, "/set"):
		f.in <- zest.Packet{Topic: "zigbee2mqtt/hall/dimmer", Payload: data, Retain: true}
	case topic == "zigbee2mqtt/bridge/request/device/reporting/configure":
		var req struct {
			Transaction string `json:"transaction"`
		}
		if err := json.Unmarshal(data, &req); err != nil {
			return err
		}
		answer, err := json.Marshal(map[string]string{"status": "ok", "transaction": req.Transaction})
		if err != nil {
			return err
		}
		f.in <- zest.Packet{Topic: "zigbee2mqtt/bridge/response/device/reporting/configure", Payload: answer}
	default:
	}
	return nil
}

func dialer(f *fakeBridge, password *string) zest.Connector {
	return func(ctx context.Context, c zest.Conn, fn func(context.Context, zest.Broker, <-chan zest.Packet) error) error {
		*password = c.Password
		if c.BrokerURL == "unreachable" {
			return errors.New("unreachable")
		}
		return fn(ctx, f, f.in)
	}
}

func TestRun(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	settings := file("settings.yaml", "rules: [{match: {model: DIM-1}, settings: {rampRate: 10}}]")
	invalid := file("invalid.yaml", "rules: []")
	reporting := file("reporting.yaml", "rules: [{match: {model: DIM-1}, settings: {rampRate: 10}, "+
		"reporting: [{endpoint: 1, cluster: genOnOff, attribute: onOff, min: 0, max: 3600}]}]")
	secret := file("password", "secret\n")
	for _, tc := range []struct {
		name        string
		args        []string
		env         map[string]string
		state       string
		offline     bool
		subErr      error
		interactive bool
		stdin       string
		code        int
		stdout      string
		stderr      string
	}{
		{name: "no command", code: 2, stderr: "usage: zest check"},
		{name: "unknown command", args: []string{"lint"}, code: 2, stderr: "usage"},
		{name: "help", args: []string{"apply", "-h"}, code: 0, stderr: "-pace duration"},
		{name: "bad flag", args: []string{"check", "-yes"}, code: 2, stderr: "flag provided but not defined: -yes"},
		{
			name: "check cannot resend", args: []string{"check", "-resend"}, code: 2,
			stderr: "flag provided but not defined: -resend",
		},
		{name: "extra argument", args: []string{"check", "extra"}, code: 2, stderr: "usage"},
		{name: "no file", args: []string{"check"}, code: 2, stderr: "zest: no settings file"},
		{name: "missing file", args: []string{"check", "-f", filepath.Join(dir, "absent")}, code: 2, stderr: "absent"},
		{name: "invalid file", args: []string{"check", "-f", invalid}, code: 2, stderr: "no rules"},
		{name: "no URL", args: []string{"check", "-f", settings}, code: 2, stderr: "MQTT_URL is not set"},
		{
			name: "no password", args: []string{"check", "-f", settings}, env: map[string]string{"MQTT_URL": "u"},
			code: 2, stderr: "MQTT_PASSWORD_FILE is not set",
		},
		{
			name: "missing password", args: []string{"check", "-f", settings},
			env:  map[string]string{"MQTT_URL": "u", "MQTT_PASSWORD_FILE": filepath.Join(dir, "none")},
			code: 2, stderr: "none",
		},
		{
			name: "unreachable", args: []string{"check"},
			env:  map[string]string{"ZEST_FILE": settings, "MQTT_URL": "unreachable", "MQTT_PASSWORD_FILE": secret},
			code: 2, stderr: "zest: unreachable",
		},
		{
			name: "refused", args: []string{"check"}, subErr: errors.New("refused"),
			env:  map[string]string{"ZEST_FILE": settings, "MQTT_URL": "u", "MQTT_PASSWORD_FILE": secret},
			code: 2, stderr: "zest: refused",
		},
		{
			name: "offline", args: []string{"check"}, state: `{"rampRate": 10}`, offline: true,
			env:  map[string]string{"ZEST_FILE": settings, "MQTT_URL": "u", "MQTT_PASSWORD_FILE": secret},
			code: 2, stderr: `zest: Zigbee2MQTT is not online: zigbee2mqtt/bridge/state is "offline"`,
		},
		{
			name: "clean", args: []string{"check"}, state: `{"rampRate": 10}`,
			env:  map[string]string{"ZEST_FILE": settings, "MQTT_URL": "u", "MQTT_PASSWORD_FILE": secret},
			code: 0, stdout: "hall/dimmer  rampRate  10       10      ok",
		},
		{
			name: "drift", args: []string{"check", "-device", "hall/*"}, state: `{"rampRate": 5}`,
			env:  map[string]string{"ZEST_FILE": settings, "MQTT_URL": "u", "MQTT_PASSWORD_FILE": secret},
			code: 1, stdout: "drift",
		},
		{
			name: "not a terminal", args: []string{"apply"}, state: `{"rampRate": 5}`,
			env:  map[string]string{"ZEST_FILE": settings, "MQTT_URL": "u", "MQTT_PASSWORD_FILE": secret},
			code: 2, stderr: "pass -yes",
		},
		{
			name: "confirmed", args: []string{"apply", "-pace", "0s"}, state: `{"rampRate": 5}`, interactive: true,
			stdin: "y\n", env: map[string]string{"ZEST_FILE": settings, "MQTT_URL": "u", "MQTT_PASSWORD_FILE": secret},
			code: 0, stdout: "1/1 hall/dimmer rampRate: set",
		},
		{
			name: "firmware update", args: []string{"apply", "-yes"}, state: `{"rampRate": 5, "update": {"state": "updating"}}`,
			env:  map[string]string{"ZEST_FILE": settings, "MQTT_URL": "u", "MQTT_PASSWORD_FILE": secret},
			code: 0, stdout: "Nothing can be written now.",
		},
		{
			name: "no state", args: []string{"apply", "-yes"}, state: `{}`,
			env:  map[string]string{"ZEST_FILE": settings, "MQTT_URL": "u", "MQTT_PASSWORD_FILE": secret},
			code: 1, stdout: "Nothing can be written now.",
		},
		{
			name: "resend", args: []string{"apply", "-yes", "-resend", "-device", "hall/*"}, state: `{"rampRate": 10}`,
			env:  map[string]string{"ZEST_FILE": reporting, "MQTT_URL": "u", "MQTT_PASSWORD_FILE": secret},
			code: 0, stdout: "2/2 hall/dimmer reporting 1/genOnOff.onOff: confirmed",
		},
		{
			name: "resend everything", args: []string{"apply", "-yes", "-resend"}, code: 2,
			stderr: "zest: -resend needs -device",
		},
		{
			name: "no resend", args: []string{"apply", "-yes"}, state: `{"rampRate": 10}`,
			env:  map[string]string{"ZEST_FILE": reporting, "MQTT_URL": "u", "MQTT_PASSWORD_FILE": secret},
			code: 0, stdout: "Nothing to change.",
		},
		{
			name: "yes", args: []string{"apply", "-yes"}, state: `{"rampRate": 5}`,
			env:  map[string]string{"ZEST_FILE": settings, "MQTT_URL": "u", "MQTT_PASSWORD_FILE": secret},
			code: 0, stdout: "1/1 hall/dimmer rampRate: set",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			var password string
			f := &fakeBridge{in: make(chan zest.Packet, 16), state: tc.state, offline: tc.offline, subErr: tc.subErr}
			code := run(t.Context(), tc.args, environment{
				getenv: func(k string) string { return tc.env[k] }, stdin: strings.NewReader(tc.stdin),
				interactive: tc.interactive, stdout: &stdout, stderr: &stderr, dial: dialer(f, &password),
			})
			if code != tc.code || !strings.Contains(stdout.String(), tc.stdout) ||
				!strings.Contains(stderr.String(), tc.stderr) {
				t.Fatalf("code %d\nstdout:\n%s\nstderr:\n%s", code, &stdout, &stderr)
			}
			if tc.state != "" && password != "secret" {
				t.Fatalf("password %q", password)
			}
		})
	}
}

func TestExit(t *testing.T) { //nolint:paralleltest // It replaces exitProcess.
	code := -1
	original := exitProcess
	exitProcess = func(c int) { code = c }
	defer func() { exitProcess = original }()
	main()
	if code != 2 {
		t.Fatal(code)
	}
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	if terminal(null) || terminal(os.NewFile(^uintptr(0), "closed")) {
		t.Fatal("terminal detection")
	}
}
