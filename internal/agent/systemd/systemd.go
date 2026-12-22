/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/ // Package systemd talks to the host's systemd over D-Bus: read a unit's state
// and restart it. Nothing else is exposed, so the agent cannot start, stop or
// edit units.
package systemd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"

	sdbus "github.com/coreos/go-systemd/v22/dbus"
	godbus "github.com/godbus/dbus/v5"
)

// State of a unit.
type State struct {
	LoadState   string // loaded, not-found, masked, ...
	ActiveState string // active, inactive, failed, activating, ...
	SubState    string // running, dead, exited, ...
	// UnitFileState is enabled, disabled, static, masked, ...
	UnitFileState string
	// ConditionFailed is true when systemd last skipped the unit because a
	// Condition of its file did not hold, such as "not in a container".
	ConditionFailed bool
}

// Units is what the agent needs from systemd.
type Units interface {
	State(ctx context.Context, unit string) (State, error)
	Restart(ctx context.Context, unit string) error
}

// Client is Units over D-Bus. It talks to systemd directly on its private
// socket when PrivateSocket exists: that needs no dbus-daemon (kind nodes
// and minimal hosts have none) and no bus policy. Otherwise it uses the
// system bus, whose address comes from DBUS_SYSTEM_BUS_ADDRESS, which the
// DaemonSet points at the host's socket. It connects on first use and again
// after an error.
type Client struct {
	// PrivateSocket is the path of systemd's private socket, as mounted,
	// e.g. /host/run/systemd/private. Empty means the system bus only.
	PrivateSocket string

	mu   sync.Mutex
	conn *sdbus.Conn
}

func (c *Client) get(ctx context.Context) (*sdbus.Conn, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn != nil && c.conn.Connected() {
		return c.conn, nil
	}
	// The connection outlives the call that makes it: other checks use it at
	// the same time and later. ctx only bounds the connecting.
	connCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, cancel)
	var conn *sdbus.Conn
	var err error
	if _, serr := os.Stat(c.PrivateSocket); c.PrivateSocket != "" && serr == nil {
		conn, err = sdbus.NewConnection(func() (*godbus.Conn, error) { return dialPrivate(connCtx, c.PrivateSocket) })
	} else {
		conn, err = sdbus.NewSystemConnectionContext(connCtx)
	}
	if !stop() && err == nil {
		conn.Close()
		err = context.Cause(ctx)
	}
	if err != nil {
		cancel()
		return nil, fmt.Errorf("connecting to systemd: %w", err)
	}
	c.conn = conn
	return conn, nil
}

// dialPrivate connects to systemd's private socket. As in go-systemd, it
// authenticates by uid and skips Hello: there is no bus daemon to greet.
func dialPrivate(ctx context.Context, path string) (*godbus.Conn, error) {
	conn, err := godbus.Dial("unix:path="+path, godbus.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	if err := conn.Auth([]godbus.Auth{godbus.AuthExternal(strconv.Itoa(os.Getuid()))}); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

// State reads a unit's load, active and sub state.
func (c *Client) State(ctx context.Context, unit string) (State, error) {
	conn, err := c.get(ctx)
	if err != nil {
		return State{}, err
	}
	props, err := conn.GetUnitPropertiesContext(ctx, unit)
	if err != nil {
		return State{}, fmt.Errorf("reading unit %s: %w", unit, err)
	}
	str := func(k string) string { s, _ := props[k].(string); return s }
	met, _ := props["ConditionResult"].(bool)
	tried, _ := props["ConditionTimestamp"].(uint64)
	return State{LoadState: str("LoadState"), ActiveState: str("ActiveState"), SubState: str("SubState"),
		UnitFileState: str("UnitFileState"), ConditionFailed: tried > 0 && !met}, nil
}

// Restart restarts a unit and waits for systemd's job to finish.
func (c *Client) Restart(ctx context.Context, unit string) error {
	conn, err := c.get(ctx)
	if err != nil {
		return err
	}
	done := make(chan string, 1)
	if _, err := conn.RestartUnitContext(ctx, unit, "replace", done); err != nil {
		return fmt.Errorf("restarting unit %s: %w", unit, err)
	}
	select {
	case result := <-done:
		if result != "done" {
			return fmt.Errorf("restarting unit %s: systemd job ended with %q", unit, result)
		}
		return nil
	case <-ctx.Done():
		return fmt.Errorf("restarting unit %s: %w", unit, context.Cause(ctx))
	}
}

// Reboot asks systemd to reboot the node: it starts reboot.target and
// returns once the job is queued. The shutdown that follows stops the agent
// too.
func (c *Client) Reboot(ctx context.Context) error {
	conn, err := c.get(ctx)
	if err != nil {
		return err
	}
	if _, err := conn.StartUnitContext(ctx, "reboot.target", "replace-irreversibly", nil); err != nil {
		return fmt.Errorf("starting reboot.target: %w", err)
	}
	return nil
}

// Close closes the connection.
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn == nil {
		return nil
	}
	c.conn.Close()
	c.conn = nil
	return nil
}

// ErrNotLoaded is returned when a unit does not exist on the node.
var ErrNotLoaded = errors.New("unit is not loaded")
