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
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

// imageNode is a node with images on a disk of 100 bytes.
type imageNode struct {
	runtimeapi.RuntimeServiceClient
	runtimeapi.ImageServiceClient
	images     []*runtimeapi.Image
	containers []*runtimeapi.Container
	// mounts are the images a container mounts as volumes.
	mounts  map[string]string
	other   uint64 // used by other files
	inodes  float64
	removed []string
	refuse  string // the image the runtime does not remove
	down    bool
	now     time.Time
	// onRemove runs after each removal.
	onRemove func()
}

func (n *imageNode) ListImages(context.Context, *runtimeapi.ListImagesRequest,
	...grpc.CallOption) (*runtimeapi.ListImagesResponse, error) {
	if n.down {
		return nil, errors.New("runtime down")
	}
	return &runtimeapi.ListImagesResponse{Images: n.images}, nil
}

func (n *imageNode) ListContainers(context.Context, *runtimeapi.ListContainersRequest,
	...grpc.CallOption) (*runtimeapi.ListContainersResponse, error) {
	return &runtimeapi.ListContainersResponse{Containers: n.containers}, nil
}

func (n *imageNode) ContainerStatus(_ context.Context, req *runtimeapi.ContainerStatusRequest,
	_ ...grpc.CallOption) (*runtimeapi.ContainerStatusResponse, error) {
	ref, ok := n.mounts[req.GetContainerId()]
	if !ok {
		return nil, status.Error(codes.NotFound, "gone")
	}
	st := &runtimeapi.ContainerStatus{}
	if ref != "" {
		st.Mounts = []*runtimeapi.Mount{{ContainerPath: "/data"}, {Image: &runtimeapi.ImageSpec{Image: ref}}}
	}
	return &runtimeapi.ContainerStatusResponse{Status: st}, nil
}

func (n *imageNode) RemoveImage(_ context.Context, req *runtimeapi.RemoveImageRequest,
	_ ...grpc.CallOption) (*runtimeapi.RemoveImageResponse, error) {
	id := req.GetImage().GetImage()
	if id == n.refuse {
		return nil, errors.New("refused")
	}
	n.images = slices.DeleteFunc(n.images, func(im *runtimeapi.Image) bool { return im.GetId() == id })
	n.removed = append(n.removed, id)
	if n.onRemove != nil {
		n.onRemove()
	}
	return &runtimeapi.RemoveImageResponse{}, nil
}

func (n *imageNode) used() float64 {
	sum := n.other
	for _, im := range n.images {
		sum += im.GetSize()
	}
	return float64(sum)
}

func (n *imageNode) ops() *Ops {
	return &Ops{
		Runtime: func(context.Context) (runtimeapi.RuntimeServiceClient, func(), error) { return n, func() {}, nil },
		Images:  func(context.Context) (runtimeapi.ImageServiceClient, func(), error) { return n, func() {}, nil },
		ImageFilesystem: func(context.Context) (float64, float64, error) {
			return n.used(), n.inodes, nil
		},
		Now:    func() time.Time { return n.now },
		Settle: time.Nanosecond,
	}
}

// watch looks at the images every minute for d.
func (n *imageNode) watch(t *testing.T, o *Ops, d time.Duration) {
	t.Helper()
	for end := n.now.Add(d); ; n.now = n.now.Add(time.Minute) {
		if _, err := o.unusedImages(context.Background()); err != nil {
			t.Fatal(err)
		}
		if !n.now.Before(end) {
			return
		}
	}
}

func image(id, tag string, size uint64) *runtimeapi.Image {
	return &runtimeapi.Image{Id: "sha256:" + id, Size: size, RepoTags: []string{tag},
		RepoDigests: []string{tag + "@sha256:digest-" + id}}
}

func newImageNode() *imageNode {
	n := &imageNode{now: time.Now(), other: 20, mounts: map[string]string{"c-run": "", "c-exited": "", "c-ref": "",
		"c-volume": "reg/volume:1"}}
	pinned := image("pinned", "reg/pinned:1", 5)
	pinned.Pinned = true
	n.images = []*runtimeapi.Image{
		image("small", "reg/small:1", 5), image("big", "reg/big:1", 20), image("middle", "reg/middle:1", 10),
		image("run", "reg/run:1", 5), image("exited", "reg/exited:1", 5), image("ref", "reg/ref:1", 5),
		image("volume", "reg/volume:1", 5), pinned, image("pause", "registry.k8s.io/pause:3.10", 5),
	}
	n.containers = []*runtimeapi.Container{
		{Id: "c-run", ImageId: "sha256:run", State: runtimeapi.ContainerState_CONTAINER_RUNNING},
		{Id: "c-exited", ImageId: "sha256:exited", State: runtimeapi.ContainerState_CONTAINER_EXITED},
		// An older runtime names the image only by its digest.
		{Id: "c-ref", ImageRef: "reg/ref:1@sha256:digest-ref"},
		{Id: "c-volume", ImageId: "sha256:run"},
	}
	return n
}

var day = kur8iov1alpha1.RemoveUnusedImagesAction{UnusedFor: metav1.Duration{Duration: 24 * time.Hour}, TargetPercent: 65}

func TestRemoveUnusedImages(t *testing.T) {
	ctx := context.Background()
	want := func(n *imageNode, ids ...string) {
		t.Helper()
		for i := range ids {
			ids[i] = "sha256:" + ids[i]
		}
		if !slices.Equal(n.removed, ids) {
			t.Fatalf("removed %v, want %v", n.removed, ids)
		}
	}

	t.Run("largest first, until below the target", func(t *testing.T) {
		n := newImageNode() // 85%
		o := n.ops()
		n.watch(t, o, 24*time.Hour)
		msg, err := o.RemoveUnusedImages(ctx, day, true)
		if err != nil || !strings.HasPrefix(msg, "dry run: would remove") || len(n.removed) != 0 {
			t.Fatalf("dry run: %q %v, removed %v", msg, err, n.removed)
		}
		if msg, err = o.RemoveUnusedImages(ctx, day, false); err != nil {
			t.Fatal(err)
		}
		// 85, 65 (not below), 55.
		want(n, "big", "middle")
		if !strings.Contains(msg, "removed 2 unused images") || !strings.Contains(msg, "55% full") {
			t.Fatal(msg)
		}
	})

	t.Run("never one in use, pinned or of the sandbox", func(t *testing.T) {
		n := newImageNode()
		n.other = 90
		o := n.ops()
		n.watch(t, o, 24*time.Hour)
		msg, err := o.RemoveUnusedImages(ctx, day, false)
		if err != nil || !strings.Contains(msg, "no more images") {
			t.Fatalf("%q %v", msg, err)
		}
		want(n, "big", "middle", "small")
	})

	t.Run("already below the target", func(t *testing.T) {
		n := newImageNode()
		n.other = 0
		n.images = n.images[:2]
		o := n.ops()
		n.watch(t, o, 24*time.Hour)
		if msg, err := o.RemoveUnusedImages(ctx, day, false); err != nil || !strings.Contains(msg, "already below") {
			t.Fatalf("%q %v", msg, err)
		}
		want(n)
	})

	t.Run("space is fine but the inodes are not", func(t *testing.T) {
		n := newImageNode()
		n.other = 0
		n.inodes = 95
		n.onRemove = func() { n.inodes -= 10 }
		o := n.ops()
		n.watch(t, o, 24*time.Hour)
		if _, err := o.RemoveUnusedImages(ctx, day, false); err != nil {
			t.Fatal(err)
		}
		want(n, "big", "middle") // 95, 85, 75
	})

	t.Run("not watched long enough", func(t *testing.T) {
		n := newImageNode()
		o := n.ops()
		n.watch(t, o, 23*time.Hour)
		if msg, err := o.RemoveUnusedImages(ctx, day, false); err != nil || !strings.Contains(msg, "nothing removed") {
			t.Fatalf("%q %v", msg, err)
		}
		want(n)
	})

	t.Run("used for a moment on the way", func(t *testing.T) {
		n := newImageNode()
		o := n.ops()
		n.watch(t, o, 20*time.Hour)
		n.mounts["c-job"] = ""
		n.containers = append(n.containers, &runtimeapi.Container{Id: "c-job", ImageId: "sha256:big"})
		n.now = n.now.Add(time.Minute)
		n.watch(t, o, time.Minute)
		n.containers = n.containers[:len(n.containers)-1]
		n.now = n.now.Add(time.Minute)
		n.watch(t, o, 5*time.Hour)
		if _, err := o.RemoveUnusedImages(ctx, day, false); err != nil {
			t.Fatal(err)
		}
		want(n, "middle", "small")
	})

	t.Run("the runtime did not answer for a while", func(t *testing.T) {
		n := newImageNode()
		o := n.ops()
		n.watch(t, o, 23*time.Hour)
		n.down = true
		if _, err := o.unusedImages(ctx); err == nil {
			t.Fatal("no error")
		}
		n.down = false
		n.now = n.now.Add(maxImageGap + time.Minute)
		n.watch(t, o, 23*time.Hour)
		if _, err := o.RemoveUnusedImages(ctx, day, false); err != nil {
			t.Fatal(err)
		}
		want(n)
	})

	t.Run("a container starts between two removals", func(t *testing.T) {
		n := newImageNode()
		n.other = 90
		n.mounts["c-new"] = ""
		n.onRemove = func() {
			n.containers = append(n.containers, &runtimeapi.Container{Id: "c-new", ImageId: "sha256:middle"})
		}
		o := n.ops()
		n.watch(t, o, 24*time.Hour)
		if _, err := o.RemoveUnusedImages(ctx, day, false); err != nil {
			t.Fatal(err)
		}
		want(n, "big", "small")
	})

	t.Run("one image is refused", func(t *testing.T) {
		n := newImageNode()
		n.refuse = "sha256:big"
		o := n.ops()
		n.watch(t, o, 24*time.Hour)
		msg, err := o.RemoveUnusedImages(ctx, day, false)
		want(n, "middle", "small") // 85, 75, 70
		if err != nil || !strings.Contains(msg, "removed 2") || !strings.Contains(msg, "1 not removed: removing reg/big:1") {
			t.Fatalf("%q %v", msg, err)
		}
	})

	t.Run("a runtime without containers is not trusted", func(t *testing.T) {
		n := newImageNode()
		o := n.ops()
		n.watch(t, o, 24*time.Hour)
		n.containers = nil
		if msg, err := o.RemoveUnusedImages(ctx, day, false); err == nil {
			t.Fatal(msg)
		}
		want(n)
	})
}

func TestIsSandboxImage(t *testing.T) {
	for name, want := range map[string]bool{
		"registry.k8s.io/pause:3.10":                  true,
		"docker.io/rancher/mirrored-pause:3.6":        true,
		"registry.k8s.io/pause@sha256:abc":            true,
		"localhost:5000/pause":                        true,
		"docker.io/library/pause-menu:1":              false,
		"docker.io/library/nginx:pause":               false,
		"registry.k8s.io/pause/other:1@sha256:0123ab": false,
	} {
		if got := isSandboxImage([]string{name}); got != want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
