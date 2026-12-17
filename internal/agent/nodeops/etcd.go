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
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	pb "go.etcd.io/etcd/api/v3/etcdserverpb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

// EtcdDefragment defragments the node's own etcd member. The member does not
// serve while it runs, so the safety gate lets it run only while the other
// members keep quorum, and on one member at a time. It refuses when the
// member reports errors or knows no leader: a cluster in trouble needs a
// human, not a defragmentation.
func (o *Ops) EtcdDefragment(ctx context.Context, dryRun bool) (string, error) {
	m, done, err := o.etcdClient(ctx)
	if err != nil {
		return "", err
	}
	defer done()
	before, err := m.Status(ctx, &pb.StatusRequest{})
	if err != nil {
		return "", fmt.Errorf("etcd status: %w", err)
	}
	id := before.GetHeader().GetMemberId()
	switch {
	case len(before.Errors) > 0:
		return "", fmt.Errorf("etcd member %x reports errors (%s); not defragmenting", id,
			strings.Join(before.Errors, "; "))
	case before.Leader == 0:
		return "", fmt.Errorf("etcd member %x knows no leader; not defragmenting", id)
	}
	if dryRun {
		return fmt.Sprintf("dry run: would defragment etcd member %x (database %s, %s in use)",
			id, mib(before.DbSize), mib(before.DbSizeInUse)), nil
	}
	if _, err := m.Defragment(ctx, &pb.DefragmentRequest{}); err != nil {
		return "", fmt.Errorf("defragmenting etcd member %x: %w", id, err)
	}
	after, err := m.Status(ctx, &pb.StatusRequest{})
	if err != nil {
		return fmt.Sprintf("defragmented etcd member %x (database was %s); status afterwards: %v",
			id, mib(before.DbSize), err), nil
	}
	return fmt.Sprintf("defragmented etcd member %x: database %s, now %s (%s in use)",
		id, mib(before.DbSize), mib(after.DbSize), mib(after.DbSizeInUse)), nil
}

// etcdClient connects to the node's own member with the distribution's
// client certificate.
func (o *Ops) etcdClient(ctx context.Context) (pb.MaintenanceClient, func(), error) {
	if o.Etcd != nil {
		return o.Etcd(ctx)
	}
	e := o.Distro.Etcd
	if e.Endpoint == "" {
		return nil, nil, fmt.Errorf("the %s distribution has no etcd member", o.Distro.Name)
	}
	host := func(p string) string { return filepath.Join(o.HostRoot, p) }
	cert, err := tls.LoadX509KeyPair(host(e.Cert), host(e.Key))
	if err != nil {
		return nil, nil, fmt.Errorf("etcd client certificate (is this node an etcd member?): %w", err)
	}
	caPEM, err := os.ReadFile(host(e.CA))
	if err != nil {
		return nil, nil, fmt.Errorf("etcd CA: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, nil, errors.New("etcd CA: no certificate in " + e.CA)
	}
	creds := credentials.NewTLS(&tls.Config{
		Certificates: []tls.Certificate{cert}, RootCAs: pool, MinVersion: tls.VersionTLS12})
	conn, err := grpc.NewClient("passthrough:///"+e.Endpoint, grpc.WithTransportCredentials(creds))
	if err != nil {
		return nil, nil, fmt.Errorf("etcd client: %w", err)
	}
	return pb.NewMaintenanceClient(conn), func() { _ = conn.Close() }, nil
}

func mib(b int64) string { return fmt.Sprintf("%d MiB", b>>20) }
