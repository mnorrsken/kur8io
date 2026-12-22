//go:build sample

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

// Command plugin-sample is the smallest useful Kuratio plugin: one probe and
// one action. The node counts as broken while the file /run/kur8io-sample/broken
// exists, and the action removes the file. See docs/plugins.md.
//
// The build tag keeps it out of every normal build; `make sample-plugin`
// tests it and builds its image.
package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/mnorrsken/kur8io/pkg/plugin/sdk"
)

// plugin looks at one file. Tests give it another path.
type plugin struct{ marker string }

func (p plugin) sdk() *sdk.Plugin {
	return &sdk.Plugin{
		Name:    "sample", // the socket's name, and the name in the Policy
		Version: "0.1.0",
		Probes: []sdk.Probe{{
			Name:        "Marker",
			Description: "Whether the marker file exists. Values: reason, the file's text.",
			Run:         p.probe,
		}},
		Actions: []sdk.Action{{
			Name:        "RemoveMarker",
			Description: "Removes the marker file.",
			Risk:        sdk.RiskLow, // it can be undone, and stops nothing
			DryRun:      true,        // Kuratio refuses an action without it
			Run:         p.remove,
		}},
	}
}

// probe reports a broken node as a Result with OK false. An error means it
// cannot say; then Kuratio opens and closes no incident.
func (p plugin) probe(context.Context, sdk.ProbeRequest) (sdk.Result, error) {
	text, err := os.ReadFile(p.marker)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return sdk.Result{OK: true, Values: map[string]any{"reason": ""}}, nil
	case err != nil:
		return sdk.Result{}, fmt.Errorf("reading the marker: %w", err)
	}
	return sdk.Result{Error: "the marker file exists",
		Values: map[string]any{"reason": strings.TrimSpace(string(text))}}, nil
}

// remove looks again before it acts: the fault was found a while ago.
func (p plugin) remove(_ context.Context, req sdk.ActRequest) (string, error) {
	if req.Target.Kind != "Node" || req.Target.Name != req.Node {
		return "", fmt.Errorf("the target %s %s is not this node", req.Target.Kind, req.Target.Name)
	}
	if _, err := os.Stat(p.marker); errors.Is(err, fs.ErrNotExist) {
		return "the marker is already gone", nil
	} else if err != nil {
		return "", fmt.Errorf("looking at the marker: %w", err)
	}
	if req.DryRun {
		return "would remove " + p.marker, nil
	}
	if err := os.Remove(p.marker); err != nil {
		return "", fmt.Errorf("removing the marker: %w", err)
	}
	return "removed " + p.marker, nil
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	p := plugin{marker: "/run/kur8io-sample/broken"}
	if err := sdk.Serve(ctx, p.sdk(), sdk.DefaultSocketDir); err != nil {
		log.Fatal(err)
	}
}
