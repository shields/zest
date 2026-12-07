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
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	root            = "zigbee2mqtt/"
	bridgeTopic     = root + "bridge/state"
	devicesTopic    = root + "bridge/devices"
	groupsTopic     = root + "bridge/groups"
	reportingTopic  = "bridge/request/device/reporting/configure"
	reportingAnswer = root + "bridge/response/device/reporting/configure"
	memberTopic     = "bridge/request/group/members/add"
	memberAnswer    = root + "bridge/response/group/members/add"
	bindTopic       = "bridge/request/device/bind"
	bindAnswer      = root + "bridge/response/device/bind"
	syncTopic       = "zest/sync"
)

var (
	errOffline  = errors.New("Zigbee2MQTT is not online")
	errNoBridge = errors.New(bridgeTopic + " was not delivered: Zigbee2MQTT has not published it, " +
		"or the broker does not let this user read it")
	errNoGroups = errors.New(groupsTopic + " was not delivered: Zigbee2MQTT has not published it, " +
		"or the broker does not let this user read it")
)

// Timeouts bound each wait on the broker or the mesh.
type Timeouts struct {
	Sync      time.Duration
	Set       time.Duration
	Get       time.Duration
	Reporting time.Duration
	Member    time.Duration
	Bind      time.Duration
	Inventory time.Duration
}

// DefaultTimeouts allow for herdsman's 10 s request timeout and its retries.
var DefaultTimeouts = Timeouts{
	Sync: 15 * time.Second, Set: 20 * time.Second, Get: 20 * time.Second,
	Reporting: 30 * time.Second, Member: 30 * time.Second, Bind: 120 * time.Second, Inventory: 10 * time.Second,
}

type answerData struct {
	Clusters []string `json:"clusters"`
	Failed   []any    `json:"failed"`
}

// response is the answer to a request, whatever its topic. Clusters and Failed
// are those of a bind answer's data.
type response struct {
	Status   string
	Error    string
	Clusters []string
	Failed   []any
}

// Session mirrors Zigbee2MQTT's retained inventory and device states. A
// goroutine drains the broker into it at all times, so a slow reader such as a
// confirmation prompt never stalls the MQTT client.
type Session struct {
	broker   Broker
	token    string
	timeouts Timeouts

	mu          sync.Mutex
	changed     chan struct{}
	err         error
	synced      bool
	bridge      string
	devices     []Device
	groups      []Group
	haveGroups  bool
	groupsErr   error
	inventories int
	states      map[string][]byte
	counts      map[string]int
	responses   map[string]response
	requests    int
}

// Open subscribes, then waits until the broker has replayed every retained
// message, which it marks by returning a nonce published after the SUBACK.
func Open(ctx context.Context, b Broker, incoming <-chan Packet, t Timeouts) (*Session, error) {
	s := &Session{
		broker: b, token: nonce(), timeouts: t, changed: make(chan struct{}),
		states: map[string][]byte{}, counts: map[string]int{}, responses: map[string]response{},
	}
	go s.drain(ctx, incoming)
	if err := b.Subscribe(ctx, []string{root + "#", syncTopic}); err != nil {
		return nil, err
	}
	if err := b.Publish(ctx, syncTopic, []byte(s.token), false); err != nil {
		return nil, err
	}
	ok, err := s.await(ctx, t.Sync, func() bool { return s.synced && s.inventories > 0 })
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("waiting for %s: %w", s.awaited(), errSlow)
	}
	return s, nil
}

func (s *Session) awaited() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.synced {
		return syncTopic
	}
	return devicesTopic
}

func (s *Session) drain(ctx context.Context, incoming <-chan Packet) {
	for {
		select {
		case <-ctx.Done():
			return
		case p := <-incoming:
			s.handle(p)
		}
	}
}

func (s *Session) handle(p Packet) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer func() {
		close(s.changed)
		s.changed = make(chan struct{})
	}()
	switch p.Topic {
	case syncTopic:
		s.synced = s.synced || (!p.Retain && string(p.Payload) == s.token)
	case bridgeTopic:
		var envelope struct {
			State string `json:"state"`
		}
		if err := unmarshal(p.Payload, &envelope); err != nil {
			s.err = fmt.Errorf("%s: %w", bridgeTopic, err)
			return
		}
		s.bridge = envelope.State
	case devicesTopic:
		devices, err := ParseDevices(p.Payload)
		if err != nil {
			s.err = err
			return
		}
		s.devices = devices
		s.inventories++
	case groupsTopic:
		groups, err := ParseGroups(p.Payload)
		s.groups, s.haveGroups, s.groupsErr = groups, err == nil, err
	case reportingAnswer, memberAnswer, bindAnswer:
		if p.Retain {
			return
		}
		var envelope struct {
			Status      string     `json:"status"`
			Error       string     `json:"error"`
			Transaction any        `json:"transaction"`
			Data        answerData `json:"data"`
		}
		if err := unmarshal(p.Payload, &envelope); err != nil {
			s.err = fmt.Errorf("%s: %w", p.Topic, err)
			return
		}
		s.responses[format(envelope.Transaction)] = response{
			envelope.Status, envelope.Error, envelope.Data.Clusters, envelope.Data.Failed,
		}
	default:
		name, ok := strings.CutPrefix(p.Topic, root)
		if ok && !strings.HasPrefix(name, "bridge/") {
			s.states[name] = p.Payload
			s.counts[name]++
		}
	}
}

// await calls ready under the lock after every message until it returns true,
// the wait times out, or the session fails.
func (s *Session) await(ctx context.Context, d time.Duration, ready func() bool) (bool, error) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	expired := false
	for {
		s.mu.Lock()
		err, ok, ch := s.err, ready(), s.changed
		s.mu.Unlock()
		switch {
		case err != nil:
			return false, err
		case ok:
			return true, nil
		case expired:
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-timer.C:
			expired = true
		case <-ch:
		}
	}
}

// view is a consistent copy of the inventory and the states of its devices.
// A device whose state is absent or empty has no entry.
type view struct {
	inv    Inventory
	states map[string]map[string]any

	// groupsErr is why bridge/groups did not parse; only a file that declares
	// groups or bindings needs it.
	groupsErr error
}

func (s *Session) view() (view, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.viewLocked()
}

func (s *Session) viewLocked() (view, error) {
	v := view{
		inv:       Inventory{Devices: s.devices, Groups: s.groups, HaveGroups: s.haveGroups},
		groupsErr: s.groupsErr,
		states:    map[string]map[string]any{},
	}
	switch {
	case s.err != nil:
		return v, s.err
	case s.bridge == "":
		return v, errNoBridge
	case s.bridge != "online":
		return v, fmt.Errorf("%w: %s is %q", errOffline, bridgeTopic, s.bridge)
	}
	for _, d := range s.devices {
		state, err := s.stateLocked(d.Name)
		if err != nil {
			return v, err
		}
		if len(state) > 0 {
			v.states[d.Name] = state
		}
	}
	return v, nil
}

func (s *Session) stateLocked(name string) (map[string]any, error) {
	state, err := ParseState(s.states[name])
	if err != nil {
		return nil, fmt.Errorf("%s%s: %w", root, name, err)
	}
	return state, nil
}

// busy names devices with a firmware update in progress or queued, which a
// write to the device could disturb. Writes to other devices go ahead, as
// commands from a home controller do during a transfer.
func (v view) busy() []string {
	var out []string
	for _, d := range v.inv.Devices {
		if update, ok := v.states[d.Name]["update"].(map[string]any); ok {
			if state := update["state"]; state == "updating" || state == "scheduled" {
				out = append(out, d.Name)
			}
		}
	}
	return out
}

// publish sends values that Load and validate have already limited to
// strings, finite numbers and booleans, which always encode.
func (s *Session) publish(ctx context.Context, topic string, body map[string]any) error {
	data, err := json.Marshal(body, json.Deterministic(true))
	if err != nil {
		panic(err)
	}
	return s.broker.Publish(ctx, topic, data, false)
}
