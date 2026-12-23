// SPDX-FileCopyrightText: 2025 SAP SE or an SAP affiliate company
// SPDX-License-Identifier: Apache-2.0
package controllers

import (
	"fmt"
	"time"

	gardenerv1beta1 "github.com/gardener/gardener/pkg/apis/core/v1beta1"

	"github.com/cobaltcore-dev/cloud-profile-sync/api/v1alpha1"
	"github.com/cobaltcore-dev/cloud-profile-sync/cloudprofilesync/ossync"
)

// Filter holds the parameters for garbage-collection filtering. It is a pure,
// I/O-free value: given a slice of SourceImages it returns the subset that
// should remain, without mutating the input or performing any network calls.
// The age of an image is its SourceImage.PublishedAt, which the source fills in
// from the same registry lookup that the stabilization period uses.
type Filter struct {
	// Protected is the set of versions (full tags) and clean versions that are
	// in use (e.g. referenced by a Shoot) and must never be collected. Keys must
	// be in SourceImage.Version / CleanVersion space (normalized).
	Protected map[string]struct{}
	// Cutoff is the age boundary: images published before Cutoff are candidates
	// for collection.
	Cutoff time.Time
}

// Filter returns the subset of images that should remain. It never mutates its
// input and preserves order.
func (f *Filter) Filter(images []ossync.SourceImage) []ossync.SourceImage {
	kept := make([]ossync.SourceImage, 0, len(images))
	for _, img := range images {
		if f.keep(img) {
			kept = append(kept, img)
		}
	}
	return kept
}

// protected reports whether the image's full tag or clean version is in use.
func (f *Filter) protected(img ossync.SourceImage) bool {
	if _, ok := f.Protected[img.Version]; ok {
		return true
	}
	if img.CleanVersion != "" {
		if _, ok := f.Protected[img.CleanVersion]; ok {
			return true
		}
	}
	return false
}

func (f *Filter) keep(img ossync.SourceImage) bool {
	// Referenced versions are always kept, by full tag or by clean version.
	if f.protected(img) {
		return true
	}
	// Fetch guarantees a publish time; if one is missing anyway, never collect
	// what cannot be judged.
	if img.PublishedAt.IsZero() {
		return true
	}
	// Keep unless strictly older than the cutoff.
	return !img.PublishedAt.Before(f.Cutoff)
}

func (r *Reconciler) buildGCFilter(mcp *v1alpha1.ManagedCloudProfile, shoots *gardenerv1beta1.ShootList, update v1alpha1.MachineImageUpdate) (ossync.VersionFilter, error) {
	if mcp.Spec.GarbageCollection == nil || !mcp.Spec.GarbageCollection.Enabled {
		return nil, nil
	}
	// Garbage collection only removes machine image versions, so honor the
	// machine image pause here too.
	if mcp.Spec.MachineImagesPaused {
		return nil, nil
	}
	// Garbage collection is only supported for OCI-sourced images.
	if update.Source.OCI == nil {
		return nil, nil
	}
	if mcp.Spec.GarbageCollection.MaxAge.Duration < 0 {
		return nil, fmt.Errorf("invalid garbage collection maxAge: %s", mcp.Spec.GarbageCollection.MaxAge.String())
	}

	return &Filter{
		Protected: referencedVersions(shoots, mcp.Name, update.ImageName),
		Cutoff:    time.Now().Add(-mcp.Spec.GarbageCollection.MaxAge.Duration),
	}, nil
}

func referencedVersions(shoots *gardenerv1beta1.ShootList, cloudProfileName, imageName string) map[string]struct{} {
	referenced := make(map[string]struct{})
	// shoots is nil when no feature needing them (GC, blocklist/allowlist,
	// Kubernetes updates) is configured.
	if shoots == nil {
		return referenced
	}
	for _, shoot := range shoots.Items {
		if shoot.Spec.CloudProfile == nil || shoot.Spec.CloudProfile.Name != cloudProfileName {
			continue
		}
		for _, worker := range shoot.Spec.Provider.Workers {
			if worker.Machine.Image == nil || worker.Machine.Image.Name != imageName {
				continue
			}
			if worker.Machine.Image.Version != nil {
				referenced[ossync.NormalizeTag(*worker.Machine.Image.Version)] = struct{}{}
			}
		}
	}
	return referenced
}
