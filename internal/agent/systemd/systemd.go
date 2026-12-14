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
	"sync"

	sdbus "github.com/coreos/go-systemd/v22/dbus"
)

// State of a unit.
type State struct {
	LoadState   string // loaded, not-found, masked, ...
	ActiveState string // active, inactive, failed, activating, ...
	SubState    string // running, dead, exited, ...
}

// Units is what the agent needs from systemd.
type Units interface {
	State(ctx context.Context, unit string) (State, error)
	Restart(ctx context.Context, unit string) error
}

// Client is Units over the system bus. The bus address comes from
// DBUS_SYSTEM_BUS_ADDRESS, which the DaemonSet points at the host's socket.
// It connects on first use and again after an error.
type Client struct {
	mu   sync.Mutex
	conn *sdbus.Conn
}

func (c *Client) get(ctx context.Context) (*sdbus.Conn, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn != nil && c.conn.Connected() {
		return c.conn, nil
	}
	conn, err := sdbus.NewSystemConnectionContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("connecting to systemd: %w", err)
	}
	c.conn = conn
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
	return State{LoadState: str("LoadState"), ActiveState: str("ActiveState"), SubState: str("SubState")}, nil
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
