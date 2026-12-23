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
*/

package ovn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"time"
)

// DefaultNorthbound is the northbound database of the node's own zone, as
// OKD and OpenShift place it on the host.
const DefaultNorthbound = "/run/ovn-ic/ovnnb_db.sock"

// maxRows caps the answer of the northbound database: some 100 bytes a row.
const maxRows = 64 << 20

// columnIDs is the map column in which ovnkube notes what a row is for.
const columnIDs = "external_ids"

// table is one table to read: the columns of the rows that match where, a
// list of OVSDB conditions such as ["priority", "==", 100].
type table struct {
	name    string
	where   []any
	columns []string
}

// row is one row of the database, by column.
type row map[string]any

// readRows reads tables from the OVSDB server at the Unix socket, in one
// transaction, so that they fit together. The socket would take changes too;
// the only operation this package ever sends is "select" (RFC 7047, 5.2.2).
func readRows(ctx context.Context, socket string, tables ...table) ([][]row, error) {
	params := make([]any, 0, 1+len(tables))
	params = append(params, "OVN_Northbound")
	for _, t := range tables {
		where := t.where
		if where == nil {
			where = []any{}
		}
		params = append(params, map[string]any{"op": "select", "table": t.name, "where": where, "columns": t.columns})
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, fmt.Errorf("the northbound database: %w", err)
	}
	defer func() { _ = conn.Close() }()
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(maxWait)
	}
	if err := conn.SetDeadline(deadline); err != nil {
		return nil, err
	}
	const id = "kur8io"
	if err := json.NewEncoder(conn).Encode(map[string]any{"method": "transact", "params": params, "id": id}); err != nil {
		return nil, fmt.Errorf("asking the northbound database: %w", err)
	}
	dec := json.NewDecoder(io.LimitReader(conn, maxRows))
	for {
		var msg struct {
			ID     any             `json:"id"`
			Error  json.RawMessage `json:"error"`
			Result []struct {
				Rows    []row  `json:"rows"`
				Error   string `json:"error"`
				Details string `json:"details"`
			} `json:"result"`
		}
		if err := dec.Decode(&msg); err != nil {
			return nil, fmt.Errorf("reading the northbound database: %w", err)
		}
		if msg.ID != id {
			// The server's own "echo", which asks whether this end lives.
			continue
		}
		if len(msg.Error) > 0 && string(msg.Error) != "null" {
			return nil, fmt.Errorf("the northbound database refused: %s", msg.Error)
		}
		// An error is an element of its own after the results that worked.
		for _, r := range msg.Result {
			if r.Error != "" {
				return nil, fmt.Errorf("the northbound database refused: %s: %s", r.Error, r.Details)
			}
		}
		if len(msg.Result) != len(tables) {
			return nil, errors.New("the northbound database sent another number of tables than asked for")
		}
		out := make([][]row, len(tables))
		for i, r := range msg.Result {
			out[i] = r.Rows
		}
		return out, nil
	}
}

// text returns a string column, "" for one that is empty.
func (r row) text(column string) string {
	s, _ := r[column].(string)
	return s
}

// pairs returns a map column, which OVSDB sends as ["map", [[key, value]]].
func (r row) pairs(column string) map[string]string {
	out := map[string]string{}
	outer, _ := r[column].([]any)
	if len(outer) != 2 || outer[0] != "map" {
		return out
	}
	list, _ := outer[1].([]any)
	for _, x := range list {
		kv, _ := x.([]any)
		if len(kv) != 2 {
			continue
		}
		k, ok1 := kv[0].(string)
		v, ok2 := kv[1].(string)
		if ok1 && ok2 {
			out[k] = v
		}
	}
	return out
}
