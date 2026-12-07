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

// Command zest checks and applies declared Zigbee2MQTT device settings.
package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"flag"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"msrl.dev/zest"
)

const usage = `usage: zest check [-f FILE] [-device PATTERN]
       zest apply [-f FILE] [-device PATTERN] [-yes] [-pace DURATION] [-resend]`

var (
	errNoFile     = errors.New("no settings file: pass -f or set ZEST_FILE")
	errResendAll  = errors.New("-resend needs -device")
	errNoPassword = errors.New("MQTT_PASSWORD_FILE is not set")
	errNoURL      = errors.New("MQTT_URL is not set")
)

type environment struct {
	getenv      func(string) string
	stdin       io.Reader
	interactive bool
	stdout      io.Writer
	stderr      io.Writer
	dial        zest.Connector
}

// run returns the exit status: 0 when everything matches or was applied, 1
// when something differs or a write was not confirmed, and 2 on an error. An
// apply that held values back only for a firmware update returns 0.
func run(ctx context.Context, args []string, env environment) int {
	logger := log.New(env.stderr, "", 0)
	if len(args) == 0 || (args[0] != "check" && args[0] != "apply") {
		logger.Print(usage)
		return 2
	}
	var act action = func(_ context.Context, s *zest.Session, o *zest.Options) (bool, error) { return zest.Check(s, o) }
	flags := flag.NewFlagSet("zest "+args[0], flag.ContinueOnError)
	flags.SetOutput(env.stderr)
	file := flags.String("f", "", "settings file (default $ZEST_FILE)")
	device := flags.String("device", "", "only devices whose friendly name matches this pattern")
	yes := new(bool)
	pace := new(time.Duration)
	resend := new(bool)
	if args[0] == "apply" {
		act = zest.Apply
		yes = flags.Bool("yes", false, "apply without asking")
		pace = flags.Duration("pace", 2*time.Second, "pause between writes")
		resend = flags.Bool("resend", false, "write again what is ok, for a device reset in place")
	}
	switch err := flags.Parse(args[1:]); {
	case errors.Is(err, flag.ErrHelp):
		return 0
	case err != nil:
		return 2
	}
	if flags.NArg() > 0 {
		logger.Print(usage)
		return 2
	}
	if *resend && *device == "" {
		logger.Print("zest: ", errResendAll)
		return 2
	}
	o := &zest.Options{
		Device: *device, Yes: *yes, Pace: *pace, Resend: *resend, Out: env.stdout, Timeouts: zest.DefaultTimeouts,
	}
	if env.interactive {
		o.Prompt = env.stdin
	}
	clean, err := execute(ctx, env, cmp.Or(*file, env.getenv("ZEST_FILE")), act, o)
	switch {
	case err != nil:
		logger.Print("zest: ", err)
		return 2
	case !clean:
		return 1
	default:
		return 0
	}
}

type action func(context.Context, *zest.Session, *zest.Options) (bool, error)

func execute(ctx context.Context, env environment, file string, act action, o *zest.Options) (bool, error) {
	if file == "" {
		return false, errNoFile
	}
	data, err := os.ReadFile(filepath.Clean(file)) //nolint:gosec // Reading the file the user names is the point.
	if err != nil {
		return false, err
	}
	if o.Config, err = zest.Load(bytes.NewReader(data)); err != nil {
		return false, err
	}
	brokerURL := env.getenv("MQTT_URL")
	if brokerURL == "" {
		return false, errNoURL
	}
	passwordFile := env.getenv("MQTT_PASSWORD_FILE")
	if passwordFile == "" {
		return false, errNoPassword
	}
	password, err := os.ReadFile(filepath.Clean(passwordFile))
	if err != nil {
		return false, err
	}
	conn := zest.Conn{
		BrokerURL: brokerURL,
		Username:  cmp.Or(env.getenv("MQTT_USERNAME"), "zest"),
		Password:  strings.TrimRight(string(password), "\r\n"),
	}
	var clean bool
	err = env.dial(ctx, conn, func(ctx context.Context, b zest.Broker, incoming <-chan zest.Packet) error {
		s, openErr := zest.Open(ctx, b, incoming, o.Timeouts)
		if openErr != nil {
			return openErr
		}
		var actErr error
		clean, actErr = act(ctx, s, o)
		return actErr
	})
	return clean, err
}

func terminal(f *os.File) bool {
	return term.IsTerminal(int(f.Fd()))
}

var exitProcess = os.Exit

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], environment{
		getenv: os.Getenv, stdin: os.Stdin, interactive: terminal(os.Stdin),
		stdout: os.Stdout, stderr: os.Stderr, dial: zest.Dial,
	})
	stop()
	exitProcess(code)
}
