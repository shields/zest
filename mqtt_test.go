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
	"crypto/tls"
	"errors"
	"io"
	"net"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/eclipse/paho.golang/autopaho"
	"github.com/eclipse/paho.golang/paho"
)

var errDenied = errors.New("refused")

// fakeManager records what it is asked and fails the way paho does, which is
// to return the broker's response together with the error.
type fakeManager struct {
	failure    error
	published  []*paho.Publish
	subscribed []*paho.Subscribe
}

func (f *fakeManager) Publish(_ context.Context, p *paho.Publish) (*paho.PublishResponse, error) {
	f.published = append(f.published, p)
	if f.failure != nil {
		return &paho.PublishResponse{ReasonCode: 0x87}, f.failure
	}
	return &paho.PublishResponse{}, nil
}

func (f *fakeManager) Subscribe(_ context.Context, s *paho.Subscribe) (*paho.Suback, error) {
	f.subscribed = append(f.subscribed, s)
	if f.failure != nil {
		return &paho.Suback{Reasons: []byte{0x87, 0}}, f.failure
	}
	return &paho.Suback{Reasons: []byte{1, 1}}, nil
}

func TestTransport(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := new(fakeManager)
	b := transport{f}
	if err := b.Subscribe(ctx, []string{"a/#", "b"}); err != nil {
		t.Fatal(err)
	}
	if err := b.Publish(ctx, "a/b", []byte("x"), true); err != nil {
		t.Fatal(err)
	}
	subs, p := f.subscribed[0].Subscriptions, f.published[0]
	if len(subs) != 2 || subs[0].Topic != "a/#" || subs[1].Topic != "b" || subs[0].QoS != 1 || subs[1].QoS != 1 ||
		p.Topic != "a/b" || string(p.Payload) != "x" || p.QoS != 1 || !p.Retain {
		t.Fatal(subs, p)
	}
	f.failure = errDenied
	err := b.Subscribe(ctx, []string{"a/#", "b"})
	if !errors.Is(err, errDenied) || !strings.Contains(err.Error(), "a/#, b") {
		t.Fatal(err)
	}
	if err = b.Publish(ctx, "a/b", nil, false); !errors.Is(err, errDenied) || !strings.Contains(err.Error(), "a/b") {
		t.Fatal(err)
	}
}

func TestClientConfig(t *testing.T) {
	t.Parallel()
	for _, u := range []string{"", "mqtt://", "mqtt://:1883", "http://host", "tls://user:pass@host", "%"} {
		if _, err := (Conn{BrokerURL: u}).clientConfig(t.Context(), nil); !errors.Is(err, errURL) {
			t.Fatal(u, err)
		}
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	cfg, err := Conn{BrokerURL: "tls://host:8883", Username: "u", Password: "p"}.clientConfig(canceled, nil)
	if err != nil || cfg.TlsCfg.MinVersion != tls.VersionTLS13 || cfg.TlsCfg.ServerName != "host" ||
		string(cfg.ConnectPassword) != "p" || !strings.HasPrefix(cfg.ClientID, "zest-") {
		t.Fatal(cfg, err)
	}
	for u, want := range map[string]string{
		"mqtt://host": "host:1883", "tls://host": "host:8883", "tls://[::1]": "[::1]:8883", "mqtt://host:1884": "host:1884",
	} {
		cfg, err = Conn{BrokerURL: u}.clientConfig(canceled, nil)
		if err != nil || cfg.ServerUrls[0].Host != want {
			t.Fatal(u, cfg.ServerUrls, err)
		}
	}
	if cfg, err = (Conn{BrokerURL: "tls://[::1]:8883"}).clientConfig(canceled, nil); err != nil ||
		cfg.TlsCfg.ServerName != "::1" {
		t.Fatal(cfg.TlsCfg, err)
	}
	if cfg.OnConnectionDown() {
		t.Fatal("reconnects")
	}
	if _, lateErr := cfg.OnPublishReceived[0](paho.PublishReceived{Packet: &paho.Publish{}}); lateErr == nil {
		t.Fatal("late callback")
	}
	incoming := make(chan Packet, 1)
	cfg, _ = Conn{BrokerURL: "mqtt://host"}.clientConfig(t.Context(), incoming)
	ok, err := cfg.OnPublishReceived[0](paho.PublishReceived{Packet: &paho.Publish{Topic: "t", Retain: true}})
	if p := <-incoming; err != nil || !ok || p.Topic != "t" || !p.Retain {
		t.Fatal(p, ok, err)
	}
}

func noop(context.Context, Broker, <-chan Packet) error { return nil }

func TestConnectFailures(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	if err := Dial(ctx, Conn{BrokerURL: "bad"}, noop); !errors.Is(err, errURL) {
		t.Fatal(err)
	}
	refuse := func(context.Context, autopaho.ClientConfig) (*autopaho.ConnectionManager, error) {
		return nil, errDenied
	}
	if err := connectWith(ctx, Conn{BrokerURL: "mqtt://host"}, refuse, noop); !errors.Is(err, errDenied) {
		t.Fatal(err)
	}
	closed := listen(t)
	closed.Close()
	guard, stop := context.WithTimeout(ctx, 30*time.Second)
	defer stop()
	err := Dial(guard, Conn{BrokerURL: "mqtt://" + closed.Addr().String(), Timeout: time.Minute}, noop)
	if err == nil || errors.Is(err, errSlow) || !strings.Contains(err.Error(), "connecting to mqtt://") {
		t.Fatal(err)
	}
	silent := listen(t)
	defer silent.Close()
	go func() {
		for {
			conn, acceptErr := silent.Accept()
			if acceptErr != nil {
				return
			}
			defer conn.Close()
		}
	}()
	err = Dial(ctx, Conn{BrokerURL: "mqtt://" + silent.Addr().String(), Timeout: 50 * time.Millisecond}, noop)
	if !errors.Is(err, errSlow) {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err = Dial(canceled, Conn{BrokerURL: "mqtt://" + silent.Addr().String()}, noop); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func listen(t *testing.T) net.Listener {
	t.Helper()
	l, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestRunWhileUp(t *testing.T) {
	t.Parallel()
	done := make(chan struct{})
	close(done)
	wait := func(ctx context.Context, _ Broker, _ <-chan Packet) error {
		<-ctx.Done()
		return ctx.Err()
	}
	if err := runWhileUp(t.Context(), nil, nil, done, wait); !errors.Is(err, errLost) {
		t.Fatal(err)
	}
	fail := func(context.Context, Broker, <-chan Packet) error { return errDenied }
	if err := runWhileUp(t.Context(), nil, nil, nil, fail); !errors.Is(err, errDenied) {
		t.Fatal(err)
	}
}

func TestOpen(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	short := quick
	short.Sync = 20 * time.Millisecond
	for name, tc := range map[string]struct {
		setup func(*fakeZ2M)
		want  error
		text  string
	}{
		"refused":      {func(z *fakeZ2M) { z.subErr = errDenied }, errDenied, ""},
		"no fence":     {func(z *fakeZ2M) { z.failOn = syncTopic }, errDenied, ""},
		"no answer":    {func(z *fakeZ2M) { z.noSync = true }, errSlow, "waiting for " + syncTopic},
		"no inventory": {func(z *fakeZ2M) { z.noDevices = true }, errSlow, "waiting for " + devicesTopic},
		"broken":       {func(z *fakeZ2M) { z.inventory = "bad" }, nil, ""},
		"not JSON":     {func(z *fakeZ2M) { z.bridge = "online" }, nil, ""},
	} {
		z := newFake()
		tc.setup(z)
		_, err := Open(ctx, z, z.in, short)
		if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) || !strings.Contains(err.Error(), tc.text) {
			t.Fatal(name, err)
		}
	}
	z := newFake()
	z.noSync = true
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := Open(canceled, z, z.in, quick); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	(&Session{}).drain(canceled, nil)
}

func TestPublishEncodes(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("unencodable value sent")
		}
	}()
	s := &Session{broker: newFake()}
	s.publish(t.Context(), "t", map[string]any{"c": make(chan int)})
}

func TestBroker(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	l := listen(t)
	_, port, _ := net.SplitHostPort(l.Addr().String())
	l.Close()
	cmd := exec.CommandContext(ctx, "mosquitto", "-p", port)
	cmd.Stdout = io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		conn, err := net.DialTimeout("tcp", "127.0.0.1:"+port, 100*time.Millisecond)
		if err == nil {
			conn.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("broker startup timeout")
		}
	}
	publish := func(topic, data string) {
		t.Helper()
		pub := exec.CommandContext(ctx, "mosquitto_pub", "-h", "127.0.0.1", "-p", port,
			"-t", root+topic, "-m", data, "-r", "-q", "1")
		if out, err := pub.CombinedOutput(); err != nil {
			t.Fatal(string(out), err)
		}
	}
	publish("bridge/state", `{"state":"online"}`)
	publish("bridge/devices", inventory)
	publish("hall/dimmer", `{"rampRate": 10, "mode": "Dimmer"}`)
	publish("hall/second", `{"rampRate": 10, "mode": "On/Off"}`)
	o, out := options(t, "rules: [{match: {model: DIM-1}, settings: {rampRate: 10}}]")
	var clean bool
	err := Dial(ctx, Conn{BrokerURL: "mqtt://127.0.0.1:" + port}, func(ctx context.Context, b Broker,
		incoming <-chan Packet,
	) error {
		s, err := Open(ctx, b, incoming, quick)
		if err != nil {
			return err
		}
		clean, err = Check(s, o)
		return err
	})
	if err != nil || !clean || !bytes.Contains(out.Bytes(), []byte("hall/second  rampRate  10")) {
		t.Fatal(clean, err, out)
	}
}
