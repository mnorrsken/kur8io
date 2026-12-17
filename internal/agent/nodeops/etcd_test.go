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

package nodeops

import (
	"context"
	"strings"
	"testing"

	pb "go.etcd.io/etcd/api/v3/etcdserverpb"
	"google.golang.org/grpc"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
	"github.com/mnorrsken/kur8io/internal/agent/distro"
)

// fakeMember is an etcd member whose database shrinks to what is in use
// when defragmented.
type fakeMember struct {
	pb.MaintenanceClient
	leader       uint64
	errs         []string
	size, inUse  int64
	defragmented int
}

func (f *fakeMember) Status(context.Context, *pb.StatusRequest, ...grpc.CallOption) (*pb.StatusResponse, error) {
	return &pb.StatusResponse{Header: &pb.ResponseHeader{MemberId: 0xabc}, Leader: f.leader, Errors: f.errs,
		DbSize: f.size, DbSizeInUse: f.inUse}, nil
}

func (f *fakeMember) Defragment(context.Context, *pb.DefragmentRequest,
	...grpc.CallOption) (*pb.DefragmentResponse, error) {
	f.defragmented++
	f.size = f.inUse
	return &pb.DefragmentResponse{}, nil
}

func TestEtcdDefragment(t *testing.T) {
	tests := []struct {
		name   string
		member fakeMember
		dryRun bool
		want   string
		err    string
		defrag int
	}{
		{name: "defragments", member: fakeMember{leader: 1, size: 300 << 20, inUse: 100 << 20},
			want: "defragmented etcd member abc: database 300 MiB, now 100 MiB (100 MiB in use)", defrag: 1},
		{name: "dry run", member: fakeMember{leader: 1, size: 300 << 20, inUse: 100 << 20}, dryRun: true,
			want: "dry run: would defragment etcd member abc (database 300 MiB, 100 MiB in use)"},
		{name: "no leader", member: fakeMember{size: 300 << 20}, err: "knows no leader"},
		{name: "member errors", member: fakeMember{leader: 1, errs: []string{"memberID:1 alarm:NOSPACE"}},
			err: "reports errors (memberID:1 alarm:NOSPACE)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := tt.member
			o := &Ops{Etcd: func(context.Context) (pb.MaintenanceClient, func(), error) { return &m, func() {}, nil }}
			got, err := o.Run(context.Background(), kur8iov1alpha1.Action{Type: kur8iov1alpha1.ActionEtcdDefragment},
				tt.dryRun)
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Fatalf("error %v, want %q", err, tt.err)
				}
			} else if err != nil || got != tt.want {
				t.Fatalf("got %q, %v; want %q", got, err, tt.want)
			}
			if m.defragmented != tt.defrag {
				t.Fatalf("defragmented %d times, want %d", m.defragmented, tt.defrag)
			}
		})
	}
}

func TestEtcdDefragmentNoCertificate(t *testing.T) {
	o := &Ops{HostRoot: t.TempDir(), Distro: distro.Distribution{Name: "kubeadm", Etcd: distro.Etcd{
		Endpoint: "127.0.0.1:2379", CA: "/ca.crt", Cert: "/client.crt", Key: "/client.key"}}}
	_, err := o.EtcdDefragment(context.Background(), true)
	if err == nil || !strings.Contains(err.Error(), "is this node an etcd member?") {
		t.Fatalf("error %v", err)
	}
}
