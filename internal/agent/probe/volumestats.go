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

package probe

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// DefaultKubeletURL is the kubelet's API on the node. The agent runs on the
// host network.
const DefaultKubeletURL = "https://127.0.0.1:10250"

// maxSummaryBody bounds the kubelet's stats summary: about 1 kB per pod.
const maxSummaryBody = 16 << 20

// pemCertificate is the PEM block type of a certificate.
const pemCertificate = "CERTIFICATE"

// maxClaimPods bounds the pods listed for one claim.
const maxClaimPods = 5

// summary is the part of the kubelet's /stats/summary this probe reads.
type summary struct {
	Node struct {
		Fs     *fsStats `json:"fs"`
		Rlimit struct {
			MaxPID  *int64 `json:"maxpid"`
			CurProc *int64 `json:"curproc"`
		} `json:"rlimit"`
		Runtime struct {
			ImageFs *fsStats `json:"imageFs"`
		} `json:"runtime"`
	} `json:"node"`
	Pods []struct {
		PodRef struct {
			Name      string `json:"name"`
			Namespace string `json:"namespace"`
		} `json:"podRef"`
		Volume []struct {
			PVCRef *struct {
				Name      string `json:"name"`
				Namespace string `json:"namespace"`
			} `json:"pvcRef"`
			CapacityBytes  *uint64 `json:"capacityBytes"`
			UsedBytes      *uint64 `json:"usedBytes"`
			AvailableBytes *uint64 `json:"availableBytes"`
			Inodes         *uint64 `json:"inodes"`
			InodesUsed     *uint64 `json:"inodesUsed"`
		} `json:"volume"`
	} `json:"pods"`
}

// fsStats is a filesystem as the kubelet sees it. usedBytes is left out: for
// the images' filesystem it counts the images only.
type fsStats struct {
	CapacityBytes  *uint64 `json:"capacityBytes"`
	AvailableBytes *uint64 `json:"availableBytes"`
	Inodes         *uint64 `json:"inodes"`
	InodesFree     *uint64 `json:"inodesFree"`
}

// volumeStats asks the node's kubelet for /stats/summary, with the agent's
// token (the kubelet asks the API server whether it may get nodes/stats),
// and trusts only a serving certificate found in the distribution's
// KubeletServingCerts. Each PersistentVolumeClaim mounted on the node is a
// target:
//
//	targets  list of {kind PersistentVolumeClaim, namespace, name, pods,
//	         capacityBytes, usedBytes, availableBytes, inodes, inodesUsed,
//	         usedPercent and inodesUsedPercent (of used plus available, as
//	         df counts), fullInSeconds (when the space runs out at the rate
//	         usedBytes grew over the last 30 to 60 minutes; -1 while it is
//	         not growing or for the first 10 minutes)}
//	volumes  int, how many claims the node has
//
// The kubelet refreshes its numbers about once a minute.
//
// A probe that fails names no targets, so its claims' incidents stay as they
// are: the run is an error, not a node without claims.
func volumeStats(ctx context.Context, env *Env, now time.Time, r Result) {
	r["volumes"] = int64(0)
	s, err := kubeletSummary(ctx, env, r)
	if err != nil {
		r.fail(err)
		return
	}
	targets := claimTargets(ctx, env.Samples, now, s)
	env.Samples.forgetTrends(now.Add(-2 * trendWindow))
	r["volumes"], r["targets"] = int64(len(targets)), targets
}

// kubeletSummary asks the node's kubelet for /stats/summary, and adds url to
// r unless that is nil.
func kubeletSummary(ctx context.Context, env *Env, r Result) (*summary, error) {
	base := env.KubeletURL
	if base == "" {
		base = DefaultKubeletURL
	}
	url := strings.TrimSuffix(base, "/") + "/stats/summary"
	if r != nil {
		r["url"] = url
	}
	resp, err := kubeletGet(ctx, env, url)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the kubelet answered status %d", resp.StatusCode)
	}
	var s summary
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxSummaryBody)).Decode(&s); err != nil {
		return nil, fmt.Errorf("reading the kubelet's stats summary: %w", err)
	}
	return &s, nil
}

// claimTargets makes one target per claim. A claim mounted by several pods
// of the node is counted once.
func claimTargets(ctx context.Context, samples *Samples, now time.Time, s *summary) []any {
	out := []any{}
	byKey := map[string]map[string]any{}
	for _, p := range s.Pods {
		for _, v := range p.Volume {
			if v.PVCRef == nil || v.PVCRef.Name == "" || v.CapacityBytes == nil || v.UsedBytes == nil ||
				v.AvailableBytes == nil {
				continue
			}
			key := v.PVCRef.Namespace + "/" + v.PVCRef.Name
			if t, ok := byKey[key]; ok {
				if pods := t["pods"].([]string); len(pods) < maxClaimPods && !slices.Contains(pods, p.PodRef.Name) {
					t["pods"] = append(pods, p.PodRef.Name)
				}
				continue
			}
			used, avail := float64(*v.UsedBytes), float64(*v.AvailableBytes)
			t := map[string]any{
				fieldKind: "PersistentVolumeClaim", fieldNamespace: v.PVCRef.Namespace, fieldName: v.PVCRef.Name,
				"pods":          []string{p.PodRef.Name},
				"capacityBytes": int64(*v.CapacityBytes), "usedBytes": int64(*v.UsedBytes),
				"availableBytes": int64(*v.AvailableBytes),
				"inodes":         int64(0), "inodesUsed": int64(0),
				fieldUsedPercent: percent(used, used+avail), "inodesUsedPercent": 0.0,
				"fullInSeconds": int64(-1),
			}
			if v.Inodes != nil && v.InodesUsed != nil {
				t["inodes"], t["inodesUsed"] = int64(*v.Inodes), int64(*v.InodesUsed)
				t["inodesUsedPercent"] = percent(float64(*v.InodesUsed), float64(*v.Inodes))
			}
			if rate, ok := samples.rate(ctx, "claim/"+key, now, used); ok && rate > 0 {
				t["fullInSeconds"] = int64(avail / rate)
			}
			byKey[key] = t
			out = append(out, t)
		}
	}
	return out
}

func percent(part, whole float64) float64 {
	if whole <= 0 {
		return 0
	}
	return part / whole * 100
}

// kubeletGet sends a GET to the node's kubelet with the agent's token. The
// kubelet's serving certificate is self-signed on many clusters, so it is
// trusted by being one of the certificates in the distribution's files on
// the node, which only root can write.
func kubeletGet(ctx context.Context, env *Env, url string) (*http.Response, error) {
	pinned, err := servingCerts(env)
	if err != nil {
		return nil, err
	}
	dir := env.ServiceAccountDir
	if dir == "" {
		dir = DefaultServiceAccountDir
	}
	tok, err := os.ReadFile(filepath.Join(dir, "token"))
	if err != nil {
		return nil, fmt.Errorf("reading the agent's token: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(tok)))
	client := &http.Client{Transport: &http.Transport{
		Proxy:             nil,
		DisableKeepAlives: true,
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
			// The chain and names are not checked: the certificate is
			// pinned instead, below.
			InsecureSkipVerify: true, //nolint:gosec // pinned in VerifyPeerCertificate
			VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
				if len(raw) > 0 && slices.ContainsFunc(pinned, func(c []byte) bool { return bytes.Equal(c, raw[0]) }) {
					return nil
				}
				return errors.New("the kubelet's certificate is none of the node's kubelet serving certificates")
			},
		},
	}}
	return client.Do(req)
}

// servingCerts reads the certificates in the distribution's kubelet
// serving certificate files.
func servingCerts(env *Env) ([][]byte, error) {
	var out [][]byte
	for _, f := range env.Distro.KubeletServingCerts {
		data, err := os.ReadFile(filepath.Join(env.HostRoot, f))
		if err != nil {
			continue
		}
		for {
			var b *pem.Block
			if b, data = pem.Decode(data); b == nil {
				break
			}
			if b.Type == pemCertificate {
				out = append(out, b.Bytes)
			}
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no kubelet serving certificate in %s", strings.Join(env.Distro.KubeletServingCerts, ", "))
	}
	return out, nil
}
