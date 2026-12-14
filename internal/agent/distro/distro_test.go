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
*/package distro

import (
	"os"
	"path/filepath"
	"testing"

	corev1 "k8s.io/api/core/v1"
)

func TestDetect(t *testing.T) {
	tests := map[string]string{
		"v1.37.3+k3s1": K3s,
		"v1.37.3":      Kubeadm,
		"":             Kubeadm,
	}
	for version, want := range tests {
		n := &corev1.Node{Status: corev1.NodeStatus{NodeInfo: corev1.NodeSystemInfo{KubeletVersion: version}}}
		if got := Detect(n); got != want {
			t.Errorf("Detect(%q) = %s, want %s", version, got, want)
		}
	}
}

func TestAllowed(t *testing.T) {
	k3s, err := Get(K3s)
	if err != nil {
		t.Fatal(err)
	}
	kubeadm, _ := Get(Kubeadm)
	tests := []struct {
		d    Distribution
		unit string
		want bool
	}{
		{k3s, "k3s.service", true},
		{k3s, "k3s-agent.service", true},
		{k3s, "kubelet.service", false},
		{kubeadm, "kubelet.service", true},
		{kubeadm, "containerd.service", true},
		{kubeadm, "sshd.service", false},
		{kubeadm, "kubelet", false},
	}
	for _, tt := range tests {
		if got := tt.d.Allowed(tt.unit); got != tt.want {
			t.Errorf("%s.Allowed(%q) = %v, want %v", tt.d.Name, tt.unit, got, tt.want)
		}
	}
	if _, err := Get("openshift"); err == nil {
		t.Error("Get accepted an unknown distribution")
	}
}

func TestDetectHost(t *testing.T) {
	root := t.TempDir()
	if got := DetectHost(root); got != Kubeadm {
		t.Fatalf("empty host: %s", got)
	}
	if err := os.MkdirAll(filepath.Join(root, "run", "k3s", "containerd"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := DetectHost(root); got != K3s {
		t.Fatalf("host with /run/k3s: %s", got)
	}
}
