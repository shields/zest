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
	"cmp"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/eclipse/paho.golang/autopaho"
	"github.com/eclipse/paho.golang/paho"
)

var (
	errLost = errors.New("MQTT connection lost")
	errURL  = errors.New("broker must be an mqtt or tls URL without embedded credentials")
	errSlow = errors.New("timed out")
)

// Packet is a message received from the broker.
type Packet struct {
	Topic   string
	Payload []byte
	Retain  bool
}

// Broker publishes and subscribes at QoS 1.
type Broker interface {
	Subscribe(ctx context.Context, topics []string) error
	Publish(ctx context.Context, topic string, data []byte, retained bool) error
}

type transport struct{ manager mqttManager }

type mqttManager interface {
	Publish(ctx context.Context, p *paho.Publish) (*paho.PublishResponse, error)
	Subscribe(ctx context.Context, s *paho.Subscribe) (*paho.Suback, error)
}

func (t transport) Subscribe(ctx context.Context, topics []string) error {
	opts := make([]paho.SubscribeOptions, 0, len(topics))
	for _, topic := range topics {
		opts = append(opts, paho.SubscribeOptions{Topic: topic, QoS: 1})
	}
	if _, err := t.manager.Subscribe(ctx, &paho.Subscribe{Subscriptions: opts}); err != nil {
		return fmt.Errorf("subscribing to %s: %w", strings.Join(topics, ", "), err)
	}
	return nil
}

func (t transport) Publish(ctx context.Context, topic string, data []byte, retained bool) error {
	if _, err := t.manager.Publish(ctx, &paho.Publish{Topic: topic, Payload: data, QoS: 1, Retain: retained}); err != nil {
		return fmt.Errorf("publishing to %s: %w", topic, err)
	}
	return nil
}

// Conn names the broker and the credentials to use. Timeout bounds the wait for
// the connection, 15 s if zero. A failed attempt is retried after a second, and
// only the broker's refusal, such as bad credentials, ends the wait early.
type Conn struct {
	BrokerURL, Username, Password string
	Timeout                       time.Duration
}

func (c Conn) clientConfig(ctx context.Context, incoming chan<- Packet) (autopaho.ClientConfig, error) {
	var cfg autopaho.ClientConfig
	brokerURL, err := url.Parse(c.BrokerURL)
	if err != nil || brokerURL.Hostname() == "" || brokerURL.User != nil ||
		(brokerURL.Scheme != "mqtt" && brokerURL.Scheme != "tls") {
		return cfg, errURL
	}
	if brokerURL.Port() == "" {
		port := map[string]string{"mqtt": "1883", "tls": "8883"}[brokerURL.Scheme]
		brokerURL.Host = net.JoinHostPort(brokerURL.Hostname(), port)
	}
	cfg.ServerUrls = []*url.URL{brokerURL}
	// ServerName is set because autopaho's all_proxy path hands this config to
	// tls.Client, which infers none.
	cfg.TlsCfg = &tls.Config{MinVersion: tls.VersionTLS13, ServerName: brokerURL.Hostname()}
	cfg.KeepAlive = 30
	cfg.CleanStartOnInitialConnection = true
	cfg.ConnectUsername = c.Username
	cfg.ConnectPassword = []byte(c.Password)
	cfg.ClientID = "zest-" + nonce()
	cfg.OnConnectionDown = func() bool { return false }
	cfg.ReconnectBackoff = autopaho.NewConstantBackoff(time.Second)
	cfg.OnPublishReceived = []func(paho.PublishReceived) (bool, error){func(r paho.PublishReceived) (bool, error) {
		p := r.Packet
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case incoming <- Packet{p.Topic, p.Payload, p.Retain}:
			return true, nil
		}
	}}
	return cfg, nil
}

func nonce() string {
	var b [16]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Connector opens a broker connection and runs fn while it is up.
type Connector func(ctx context.Context, c Conn, fn func(context.Context, Broker, <-chan Packet) error) error

// Dial connects with autopaho; the connection is not re-established if lost.
func Dial(ctx context.Context, c Conn, fn func(context.Context, Broker, <-chan Packet) error) error {
	return connectWith(ctx, c, autopaho.NewConnection, fn)
}

func connectWith(ctx context.Context, c Conn,
	connect func(context.Context, autopaho.ClientConfig) (*autopaho.ConnectionManager, error),
	fn func(context.Context, Broker, <-chan Packet) error,
) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	incoming := make(chan Packet, 512)
	cfg, err := c.clientConfig(ctx, incoming)
	if err != nil {
		return err
	}
	wait, stop := context.WithTimeout(ctx, cmp.Or(c.Timeout, 15*time.Second))
	defer stop()
	var failure atomic.Pointer[error]
	// A network policy can refuse a new pod's connections until it has
	// admitted the pod, so only the broker's own refusal ends the wait early.
	cfg.OnConnectError = func(err error) {
		failure.Store(&err)
		if _, refused := errors.AsType[*autopaho.ConnackError](err); refused {
			stop()
		}
	}
	manager, err := connect(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { cancel(); <-manager.Done() }()
	if err = manager.AwaitConnection(wait); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		cause := errSlow
		if p := failure.Load(); p != nil {
			cause = *p
		}
		return fmt.Errorf("connecting to %s: %w", c.BrokerURL, cause)
	}
	return runWhileUp(ctx, transport{manager}, incoming, manager.Done(), fn)
}

// runWhileUp ends fn's context when the connection drops, so a lost
// connection is reported rather than waited out.
func runWhileUp(ctx context.Context, b Broker, incoming <-chan Packet, done <-chan struct{},
	fn func(context.Context, Broker, <-chan Packet) error,
) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	go func() {
		select {
		case <-done:
			cancel(errLost)
		case <-ctx.Done():
		}
	}()
	err := fn(ctx, b, incoming)
	if cause := context.Cause(ctx); errors.Is(cause, errLost) {
		return errLost
	}
	return err
}
