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
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eclipse/paho.golang/autopaho"
	"github.com/eclipse/paho.golang/packets"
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
	refusing := newFakeBroker(t, hangUp)
	guard, stop := context.WithTimeout(ctx, 30*time.Second)
	defer stop()
	err := Dial(guard, Conn{BrokerURL: "mqtt://" + refusing.Addr().String(), Timeout: 1500 * time.Millisecond}, noop)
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

const hangUp = -1

// fakeBroker answers each CONNECT with a CONNACK carrying reason, or closes the
// connection while reason is hangUp. It keeps its port throughout, so no
// parallel test can take the port between one behavior and the next.
type fakeBroker struct {
	net.Listener

	reason atomic.Int32
}

func newFakeBroker(t *testing.T, reason int32) *fakeBroker {
	t.Helper()
	b := &fakeBroker{Listener: listen(t)}
	b.reason.Store(reason)
	t.Cleanup(func() { b.Close() })
	go func() {
		for {
			conn, err := b.Accept()
			if err != nil {
				return
			}
			go serveConnack(conn, b.reason.Load())
		}
	}()
	return b
}

func serveConnack(conn net.Conn, reason int32) {
	defer conn.Close()
	if reason == hangUp {
		return
	}
	if _, err := packets.ReadPacket(conn); err != nil {
		return
	}
	connack := &packets.Connack{ReasonCode: byte(reason), Properties: &packets.Properties{}}
	if _, err := connack.WriteTo(conn); err != nil {
		return
	}
	for {
		if _, err := packets.ReadPacket(conn); err != nil {
			return
		}
	}
}

// startBroker returns the port of a mosquitto that has logged that it is
// running. Mosquitto logs that only once its listener is bound, so an exit
// before it, such as for a port another test took first, is retried on a new
// port.
func startBroker(ctx context.Context, t *testing.T) string {
	t.Helper()
	var failures []string
	for range 3 {
		l, err := new(net.ListenConfig).Listen(ctx, "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		_, port, _ := net.SplitHostPort(l.Addr().String())
		l.Close()
		cmd := exec.CommandContext(ctx, "mosquitto", "-p", port)
		cmd.Stdout = io.Discard
		stderr, err := cmd.StderrPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err = cmd.Start(); err != nil {
			t.Fatal(err)
		}
		var log strings.Builder
		lines := bufio.NewScanner(stderr)
		running := false
		for !running && lines.Scan() {
			log.WriteString(lines.Text() + "\n")
			running = strings.Contains(lines.Text(), " running")
		}
		drained := make(chan struct{})
		go func() { io.Copy(io.Discard, stderr); close(drained) }()
		stop := func() { cmd.Process.Kill(); <-drained; cmd.Wait() }
		if running {
			t.Cleanup(stop)
			return port
		}
		stop()
		failures = append(failures, log.String())
	}
	t.Fatalf("mosquitto did not start:\n%s", strings.Join(failures, "\n"))
	return ""
}

func TestConnectRetries(t *testing.T) {
	t.Parallel()
	for _, first := range []int32{
		hangUp, int32(packets.ConnackServerBusy), int32(packets.ConnackUnspecifiedError),
		int32(packets.ConnackConnectionRateExceeded),
	} {
		t.Run(strconv.Itoa(int(first)), func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			broker := newFakeBroker(t, first)
			failed := make(chan struct{})
			var once sync.Once
			connect := func(ctx context.Context, cfg autopaho.ClientConfig) (*autopaho.ConnectionManager, error) {
				next := cfg.OnConnectError
				cfg.OnConnectError = func(err error) {
					next(err)
					once.Do(func() { close(failed) })
				}
				return autopaho.NewConnection(ctx, cfg)
			}
			result := make(chan error, 1)
			go func() {
				result <- connectWith(ctx, Conn{BrokerURL: "mqtt://" + broker.Addr().String(), Timeout: 10 * time.Second},
					connect, noop)
			}()
			select {
			case <-failed:
			case err := <-result:
				t.Fatal("connected without a failure first", err)
			}
			broker.reason.Store(int32(packets.ConnackSuccess))
			if err := <-result; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestConnectRefusedByBroker(t *testing.T) {
	t.Parallel()
	for _, reason := range []byte{
		packets.ConnackNotAuthorized, packets.ConnackBadUsernameOrPassword, packets.ConnackBanned,
		packets.ConnackUseAnotherServer,
	} {
		t.Run(strconv.Itoa(int(reason)), func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			broker := newFakeBroker(t, int32(reason))
			start := time.Now()
			err := Dial(ctx, Conn{BrokerURL: "mqtt://" + broker.Addr().String(), Timeout: time.Minute}, noop)
			refusal, refused := errors.AsType[*autopaho.ConnackError](err)
			if !refused || refusal.ReasonCode != reason || time.Since(start) > 10*time.Second {
				t.Fatal(time.Since(start), err)
			}
		})
	}
}

func TestFinal(t *testing.T) {
	t.Parallel()
	refusal := func(reason byte) error {
		return autopaho.NewConnackError(errDenied, &paho.Connack{ReasonCode: reason})
	}
	for _, reason := range transient {
		if final(refusal(reason)) {
			t.Errorf("%#x is final", reason)
		}
	}
	for _, reason := range []byte{
		packets.ConnackMalformedPacket, packets.ConnackBadUsernameOrPassword, packets.ConnackNotAuthorized,
		packets.ConnackBanned, packets.ConnackServerMoved,
	} {
		if !final(refusal(reason)) {
			t.Errorf("%#x is not final", reason)
		}
	}
	if final(refusal(packets.ConnackSuccess)) || final(errDenied) {
		t.Error("final without a refusal")
	}
}

func TestConnectGivesUpOnTransientRefusal(t *testing.T) {
	t.Parallel()
	broker := newFakeBroker(t, int32(packets.ConnackServerBusy))
	start := time.Now()
	err := Dial(t.Context(), Conn{BrokerURL: "mqtt://" + broker.Addr().String(), Timeout: 1500 * time.Millisecond}, noop)
	if refusal, refused := errors.AsType[*autopaho.ConnackError](err); !refused ||
		refusal.ReasonCode != packets.ConnackServerBusy || time.Since(start) < 1500*time.Millisecond {
		t.Fatal(time.Since(start), err)
	}
}

func TestBroker(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	port := startBroker(ctx, t)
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
