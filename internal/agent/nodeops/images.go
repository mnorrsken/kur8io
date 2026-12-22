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
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	runtimeapi "k8s.io/cri-api/pkg/apis/runtime/v1"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	kur8iov1alpha1 "github.com/mnorrsken/kur8io/api/v1alpha1"
)

const (
	// imageInterval is how often the agent looks which images are in use.
	imageInterval = time.Minute
	// maxImageGap is how long the agent may have failed to look before what
	// it knew counts no more: an image can have been used meanwhile.
	maxImageGap = 10 * time.Minute
	// imageCallTimeout bounds one look at the runtime.
	imageCallTimeout = 30 * time.Second
	// imageSettle is how long after a removal the disk is read again.
	imageSettle = 3 * time.Second
	// maxImagesNamed bounds the images named in a step's message.
	maxImagesNamed = 5
	// inodeTarget is how many percent of the inodes may be used when
	// RemoveUnusedImages stops. targetPercent is about space.
	inodeTarget = 80.0

	// These match the CRD's defaults.
	defaultUnusedFor     = 24 * time.Hour
	defaultTargetPercent = 65
)

// imageUse remembers since when each image on the node has been unused. It
// is in memory only: after a restart every image counts from now, so no
// image is removed that the agent has not watched for the whole time.
//
// Times are compared by the monotonic clock: a node whose clock jumps
// forward (a Raspberry Pi has none of its own) does not make images old.
type imageUse struct {
	mu     sync.Mutex
	last   time.Time
	unused map[string]time.Time
	// mounted are the images each known container mounts as volumes. They
	// are fixed when the container is made, and only its status has them.
	mounted map[string][]string
}

// unusedImage is an image no container uses.
type unusedImage struct {
	id, name string
	size     int64
	since    time.Time
}

// observe looks at the runtime and returns the images that no container
// uses, running or stopped, largest first. Pinned images, the pod sandbox's
// and images that cannot be told apart by an ID are never among them.
func (u *imageUse) observe(ctx context.Context, rs runtimeapi.RuntimeServiceClient,
	is runtimeapi.ImageServiceClient, now func() time.Time) ([]unusedImage, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, imageCallTimeout)
	defer cancel()
	// Images first: one that is pulled and used between the two calls is
	// then not in the list at all.
	images, err := is.ListImages(ctx, &runtimeapi.ListImagesRequest{})
	if err != nil {
		return nil, fmt.Errorf("CRI ListImages: %w", err)
	}
	containers, err := rs.ListContainers(ctx, &runtimeapi.ListContainersRequest{})
	if err != nil {
		return nil, fmt.Errorf("CRI ListContainers: %w", err)
	}
	// The agent runs in a container itself. An empty list by mistake would
	// make every image look unused.
	if len(containers.GetContainers()) == 0 {
		return nil, errors.New("the container runtime lists no container; not trusting it")
	}
	used := map[string]bool{}
	mounted := make(map[string][]string, len(containers.GetContainers()))
	for _, c := range containers.GetContainers() {
		used[c.GetImageId()], used[c.GetImageRef()], used[c.GetImage().GetImage()] = true, true, true
		refs, known := u.mounted[c.GetId()]
		if !known {
			if refs, err = imageMounts(ctx, rs, c.GetId()); err != nil {
				return nil, err
			}
		}
		mounted[c.GetId()] = refs
		for _, ref := range refs {
			used[ref] = true
		}
	}
	u.mounted = mounted
	at := now()
	if at.Sub(u.last) > maxImageGap {
		u.unused = nil
	}
	u.last = at
	since := map[string]time.Time{}
	var out []unusedImage
	for _, im := range images.GetImages() {
		names := slices.Concat(im.GetRepoTags(), im.GetRepoDigests())
		if im.GetId() == "" || im.GetPinned() || isSandboxImage(names) || used[im.GetId()] ||
			slices.ContainsFunc(names, func(n string) bool { return used[n] }) {
			continue
		}
		t, ok := u.unused[im.GetId()]
		if !ok {
			t = at
		}
		since[im.GetId()] = t
		name := short(strings.TrimPrefix(im.GetId(), "sha256:"))
		if len(names) > 0 {
			name = names[0]
		}
		out = append(out, unusedImage{id: im.GetId(), name: name, size: int64(im.GetSize()), since: t})
	}
	u.unused = since
	slices.SortStableFunc(out, func(a, b unusedImage) int { return cmp.Compare(b.size, a.size) })
	return out, nil
}

// imageMounts are the images a container mounts as volumes.
func imageMounts(ctx context.Context, rs runtimeapi.RuntimeServiceClient, id string) ([]string, error) {
	st, err := rs.ContainerStatus(ctx, &runtimeapi.ContainerStatusRequest{ContainerId: id})
	if status.Code(err) == codes.NotFound {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("CRI ContainerStatus: %w", err)
	}
	var out []string
	for _, m := range st.GetStatus().GetMounts() {
		if ref := m.GetImage().GetImage(); ref != "" {
			out = append(out, ref)
		}
	}
	return out, nil
}

// isSandboxImage reports whether an image is the pause image. Runtimes pin
// theirs, but older ones do not, and no container is listed for it.
func isSandboxImage(names []string) bool {
	return slices.ContainsFunc(names, func(n string) bool {
		base, _, _ := strings.Cut(n[strings.LastIndex(n, "/")+1:], "@")
		base, _, _ = strings.Cut(base, ":")
		return base == "pause" || strings.HasSuffix(base, "-pause")
	})
}

// WatchImages keeps track of which images are in use until ctx ends.
func (o *Ops) WatchImages(ctx context.Context) {
	log := logf.FromContext(ctx).WithName("images")
	failed := false
	tick := time.NewTicker(imageInterval)
	defer tick.Stop()
	for {
		_, err := o.unusedImages(ctx)
		if err != nil && !failed && ctx.Err() == nil {
			log.Error(err, "Cannot see which images are in use; none counts as unused meanwhile")
		}
		failed = err != nil
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (o *Ops) unusedImages(ctx context.Context) ([]unusedImage, error) {
	rs, done, err := o.runtime(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	is, idone, err := o.imageService(ctx)
	if err != nil {
		return nil, err
	}
	defer idone()
	return o.images.observe(ctx, rs, is, o.now)
}

func (o *Ops) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}

// RemoveUnusedImages removes images that no container has used for
// p.UnusedFor, largest first, and reads the disk after each: it stops as
// soon as the images' filesystem is below the target. What is in use is
// looked up again before every removal. Finding nothing to remove is no
// error: the step may be one of several, and the verification sees whether
// the disk is still full.
func (o *Ops) RemoveUnusedImages(ctx context.Context, p kur8iov1alpha1.RemoveUnusedImagesAction,
	dryRun bool) (string, error) {
	unusedFor, target := p.UnusedFor.Duration, float64(p.TargetPercent)
	if unusedFor <= 0 {
		unusedFor = defaultUnusedFor
	}
	if target <= 0 {
		target = defaultTargetPercent
	}
	if o.ImageFilesystem == nil {
		return "", errors.New("this agent cannot read how full the images' filesystem is")
	}
	is, done, err := o.imageService(ctx)
	if err != nil {
		return "", err
	}
	defer done()

	var removed []string
	var freed int64
	var errs []error
	tried := map[string]bool{}
	for {
		// Every return names what was removed so far.
		used, inodes, err := o.ImageFilesystem(ctx)
		if err != nil {
			return imagesMessage(removed, freed, -1), errors.Join(append(errs,
				fmt.Errorf("reading how full the images' filesystem is: %w", err))...)
		}
		if used < target && inodes < inodeTarget {
			if len(removed) == 0 {
				return fmt.Sprintf("the images' filesystem is %d%% full, already below %d%%", int(used), int(target)), nil
			}
			return imagesMessage(removed, freed, used) + failedImages(errs), nil
		}
		images, err := o.unusedImages(ctx)
		if err != nil {
			return imagesMessage(removed, freed, used), errors.Join(append(errs, err)...)
		}
		now := o.now()
		var old []unusedImage
		for _, im := range images {
			if !tried[im.id] && now.Sub(im.since) >= unusedFor {
				old = append(old, im)
			}
		}
		if len(old) == 0 {
			if len(removed) == 0 {
				return fmt.Sprintf("nothing removed: the images' filesystem is %d%% full, and no image has been unused "+
					"for %s (%d images are unused for less)", int(used), unusedFor, len(images)), errors.Join(errs...)
			}
			return imagesMessage(removed, freed, used) + failedImages(errs) + "; no more images to remove", nil
		}
		if dryRun {
			for _, im := range old {
				removed, freed = append(removed, im.name), freed+im.size
			}
			return fmt.Sprintf("dry run: would remove images until the disk is below %d%% (now %d%%), of these %d: %s",
				int(target), int(used), len(old), nameSome(removed)), nil
		}
		im := old[0]
		tried[im.id] = true
		if _, err := is.RemoveImage(ctx, &runtimeapi.RemoveImageRequest{
			Image: &runtimeapi.ImageSpec{Image: im.id}}); err != nil {
			errs = append(errs, fmt.Errorf("removing %s: %w", im.name, err))
		} else {
			removed, freed = append(removed, im.name), freed+im.size
		}
		settle := imageSettle
		if o.Settle > 0 {
			settle = o.Settle
		}
		select {
		case <-ctx.Done():
			return imagesMessage(removed, freed, used), errors.Join(append(errs, ctx.Err())...)
		case <-time.After(settle):
		}
	}
}

// imagesMessage says what RemoveUnusedImages did. The runtime counts an
// image's size compressed or not, so the disk frees another amount.
func imagesMessage(removed []string, size int64, used float64) string {
	if len(removed) == 0 {
		return ""
	}
	msg := fmt.Sprintf("removed %d unused images (%d MiB as the runtime counts): %s", len(removed), size>>20,
		nameSome(removed))
	if used >= 0 {
		msg += fmt.Sprintf("; the disk is now %d%% full", int(used))
	}
	return msg
}

// failedImages tells of images the runtime did not remove, when others were.
func failedImages(errs []error) string {
	if len(errs) == 0 {
		return ""
	}
	return fmt.Sprintf("; %d not removed: %v", len(errs), errs[0])
}

func nameSome(names []string) string {
	if len(names) <= maxImagesNamed {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:maxImagesNamed], ", "), len(names)-maxImagesNamed)
}
