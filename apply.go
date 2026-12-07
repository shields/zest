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
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	errChanged  = errors.New("the devices changed while waiting for confirmation; run apply again")
	errNoPrompt = errors.New("standard input is not a terminal; pass -yes to apply without asking")
)

// Options control a check or an apply.
type Options struct {
	Config   *Config
	Device   string
	Yes      bool
	Pace     time.Duration
	Prompt   io.Reader
	Out      io.Writer
	Timeouts Timeouts
}

type planned struct {
	view  view
	items []Item
	notes []string
}

func (s *Session) plan(o *Options) (planned, error) {
	var p planned
	var err error
	if p.view, err = s.view(); err != nil {
		return p, err
	}
	targets, notes, err := Resolve(o.Config, p.view.devices, o.Device)
	p.notes = notes
	if err != nil {
		return p, err
	}
	p.items = Compare(targets, coordinatorAddress(p.view.devices), p.view.states)
	return p, nil
}

// printer keeps the first write error, so output can be written freely and
// checked once.
type printer struct {
	w   io.Writer
	err error
}

func (p *printer) printf(format string, args ...any) {
	if p.err == nil {
		_, p.err = fmt.Fprintf(p.w, format, args...)
	}
}

func (p *printer) failed() bool { return p.err != nil }

func (p *printer) notes(notes []string) {
	for _, n := range notes {
		p.printf("note: %s\n", n)
	}
}

func (p *printer) table(items []Item) {
	rows := make([][]string, 0, 1+len(items))
	rows = append(rows, []string{"DEVICE", "KEY", "DESIRED", "ACTUAL", "STATUS", "RULE"})
	for _, it := range items {
		rows = append(rows, []string{it.Device, it.Key, it.Desired, it.Actual, string(it.Status), it.Rule})
	}
	widths := make([]int, len(rows[0]))
	for _, row := range rows {
		for i, cell := range row {
			widths[i] = max(widths[i], utf8.RuneCountInString(cell))
		}
	}
	for _, row := range rows {
		var b strings.Builder
		for i, cell := range row[:len(row)-1] {
			b.WriteString(cell)
			b.WriteString(strings.Repeat(" ", widths[i]-utf8.RuneCountInString(cell)+2))
		}
		b.WriteString(row[len(row)-1])
		p.printf("%s\n", b.String())
	}
}

func pending(items []Item) []Item {
	return slices.DeleteFunc(slices.Clone(items), func(it Item) bool { return it.Status == StatusOK })
}

// Check prints every desired value against Zigbee2MQTT's cache and reports
// whether all of them match.
func Check(s *Session, o *Options) (bool, error) {
	out := &printer{w: o.Out}
	p, err := s.plan(o)
	out.notes(p.notes)
	if err != nil {
		return false, err
	}
	out.table(p.items)
	if slices.ContainsFunc(p.items, func(it Item) bool { return it.Reporting != nil }) {
		out.printf("Reporting is compared with Zigbee2MQTT's record of it, not read from the devices.\n")
	}
	return len(pending(p.items)) == 0, out.err
}

type outcome struct {
	text string
	ok   bool
}

// Apply writes every value that differs, one at a time, and reports whether
// each write was confirmed. Values held back for a firmware update do not
// count against it, since the next run writes them.
func Apply(ctx context.Context, s *Session, o *Options) (bool, error) {
	out := &printer{w: o.Out}
	clean, err := s.apply(ctx, o, out)
	err = errors.Join(err, out.err)
	return clean && err == nil, err
}

func (s *Session) apply(ctx context.Context, o *Options, out *printer) (bool, error) {
	p, err := s.plan(o)
	out.notes(p.notes)
	if err != nil {
		return false, err
	}
	todo := pending(p.items)
	if len(todo) == 0 {
		out.printf("Nothing to change.\n")
		return true, nil
	}
	out.table(todo)
	writes := p.writable(todo, out)
	if out.failed() {
		return false, nil
	}
	// Only a value that cannot be read counts as failed here: the next run
	// writes a device that is updating its firmware.
	clean := !slices.ContainsFunc(todo, func(it Item) bool { return it.Status == StatusUnreadable })
	if len(writes) == 0 {
		out.printf("Nothing can be written now.\n")
		return clean, nil
	}
	if !o.Yes {
		yes, err := confirm(ctx, o, out, len(writes))
		if err != nil || !yes {
			return false, err
		}
		again, err := s.plan(o)
		if err != nil {
			return false, err
		}
		if !slices.EqualFunc(writes, again.writable(pending(again.items), &printer{w: io.Discard}), sameChange) {
			return false, errChanged
		}
	}
	for i, it := range writes {
		if i > 0 {
			if err := sleep(ctx, o.Pace); err != nil {
				return false, err
			}
		}
		result, err := s.step(ctx, o, it)
		if err != nil {
			return false, err
		}
		clean = clean && result.ok
		out.printf("%d/%d %s %s: %s\n", i+1, len(writes), it.Device, it.Key, result.text)
		if out.failed() {
			return false, nil
		}
	}
	return clean, nil
}

func (p planned) writable(todo []Item, out *printer) []Item {
	busy := p.view.busy()
	skip := func(it Item) string {
		switch {
		case slices.Contains(busy, it.Device):
			return "has a firmware update in progress or queued, so nothing is written to it"
		case it.Status == StatusUnreadable:
			return "has no retained state, so its settings are not written"
		default:
			return ""
		}
	}
	notes := map[string]string{}
	for _, it := range todo {
		if why := skip(it); why != "" {
			notes[it.Device] = why
		}
	}
	for _, name := range slices.Sorted(maps.Keys(notes)) {
		out.printf("note: %s %s\n", name, notes[name])
	}
	return slices.DeleteFunc(slices.Clone(todo), func(it Item) bool { return skip(it) != "" })
}

type answer struct {
	line string
	err  error
}

// confirm reads the answer in another goroutine, so that a signal or a lost
// connection still ends the wait.
func confirm(ctx context.Context, o *Options, out *printer, n int) (bool, error) {
	if o.Prompt == nil {
		return false, errNoPrompt
	}
	out.printf("Apply %d changes? [y/N] ", n)
	answers := make(chan answer, 1)
	go func() {
		line, err := bufio.NewReader(o.Prompt).ReadString('\n')
		answers <- answer{line, err}
	}()
	var a answer
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case a = <-answers:
	}
	if a.err != nil && !errors.Is(a.err, io.EOF) {
		return false, a.err
	}
	if word := strings.ToLower(strings.TrimSpace(a.line)); word == "y" || word == "yes" {
		return true, nil
	}
	out.printf("Nothing applied.\n")
	return false, nil
}

func sameChange(a, b Item) bool {
	return a.Address == b.Address && a.Key == b.Key && a.Desired == b.Desired && a.Actual == b.Actual &&
		a.Status == b.Status
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// step plans again before each write, since the device may have changed,
// been renamed or begun a firmware update since the plan was shown.
func (s *Session) step(ctx context.Context, o *Options, want Item) (outcome, error) {
	p, err := s.plan(o)
	if err != nil {
		return outcome{}, err
	}
	i := slices.IndexFunc(p.items, func(it Item) bool { return it.Address == want.Address && it.Key == want.Key })
	if i < 0 {
		return outcome{"not written: no longer planned", false}, nil
	}
	it := p.items[i]
	switch {
	case it.Status == StatusOK:
		return outcome{"already ok", true}, nil
	case it.Status == StatusUnreadable:
		return outcome{"not written: no state from the device", false}, nil
	case slices.Contains(p.view.busy(), it.Device):
		return outcome{"not written: a firmware update is in progress or queued", true}, nil
	case it.Setting != nil:
		return s.set(ctx, o, it)
	default:
		return s.report(ctx, o, it)
	}
}

func (s *Session) count(name string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.counts[name]
}

// set confirms a write by the first state message that carries the new value:
// Zigbee2MQTT publishes it only once the device has acknowledged the write.
// If the device can be read, /get follows, and Zigbee2MQTT does not reply to
// it. The next state it publishes is the device's answer unless the read
// failed, which is only logged, or another frame from the device made it
// publish its cache first, which holds the value just written. A different
// value therefore shows that the device did not keep the write, but the same
// value does not show that it did.
func (s *Session) set(ctx context.Context, o *Options, it Item) (outcome, error) {
	st := it.Setting
	var got any
	after := func(base int) func() bool {
		return func() bool {
			if s.counts[it.Device] <= base {
				return false
			}
			state, err := s.stateLocked(it.Device)
			got = state[st.Key]
			return err == nil && equal(st.Value, got, st.Step)
		}
	}
	base := s.count(it.Device)
	if err := s.publish(ctx, root+it.Address+"/set", map[string]any{st.Key: st.Value}); err != nil {
		return outcome{}, err
	}
	ok, err := s.await(ctx, o.Timeouts.Set, after(base))
	if err != nil || !ok {
		return outcome{"unconfirmed: Zigbee2MQTT did not publish the new value", false}, err
	}
	if !st.Readable {
		return outcome{"set", true}, nil
	}
	base = s.count(it.Device)
	if err = s.publish(ctx, root+it.Address+"/get", map[string]any{st.Key: ""}); err != nil {
		return outcome{}, err
	}
	read := after(base)
	ok, err = s.await(ctx, o.Timeouts.Get, func() bool { read(); return s.counts[it.Device] > base })
	switch {
	case err != nil:
		return outcome{}, err
	case !ok:
		return outcome{"set, but reading it back timed out", false}, nil
	case !equal(st.Value, got, st.Step):
		return outcome{"set, but reads back " + format(got), false}, nil
	default:
		return outcome{"set; Zigbee2MQTT's state shows " + format(got), true}, nil
	}
}

// report configures reporting and confirms it from the inventory, which
// Zigbee2MQTT republishes with the new entry.
func (s *Session) report(ctx context.Context, o *Options, it Item) (outcome, error) {
	r := it.Reporting
	s.mu.Lock()
	s.requests++
	tx := s.token + "-" + strconv.Itoa(s.requests)
	s.mu.Unlock()
	body := map[string]any{
		"id": it.Address, "endpoint": r.Endpoint, "cluster": r.Cluster, "attribute": r.Attribute,
		"minimum_report_interval": r.Min, "maximum_report_interval": r.Max, "transaction": tx,
	}
	if r.Change != nil {
		body["reportable_change"] = *r.Change
	}
	if err := s.publish(ctx, root+reportingTopic, body); err != nil {
		return outcome{}, err
	}
	var answer response
	ok, err := s.await(ctx, o.Timeouts.Reporting, func() bool {
		var found bool
		answer, found = s.responses[tx]
		return found
	})
	switch {
	case err != nil:
		return outcome{}, err
	case !ok:
		return outcome{"failed: Zigbee2MQTT did not answer", false}, nil
	case answer.Status != "ok":
		return outcome{"failed: " + answer.Error, false}, nil
	}
	ok, err = s.await(ctx, o.Timeouts.Inventory, func() bool {
		i := slices.IndexFunc(s.devices, func(d Device) bool { return d.Address == it.Address })
		return i >= 0 && s.devices[i].compareReporting(r, coordinatorAddress(s.devices)).Status == StatusOK
	})
	if err != nil || !ok {
		return outcome{"unconfirmed: " + devicesTopic + " does not show it", false}, err
	}
	return outcome{"confirmed", true}, nil
}
