// SPDX-FileCopyrightText: 2025 SAP SE or an SAP affiliate company
// SPDX-License-Identifier: Apache-2.0
package controllers

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/blang/semver/v4"
	gardenerv1beta1 "github.com/gardener/gardener/pkg/apis/core/v1beta1"
	"github.com/go-logr/logr"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/cobaltcore-dev/cloud-profile-sync/api/v1alpha1"
	"github.com/cobaltcore-dev/cloud-profile-sync/cloudprofilesync/k8ssync"
	"github.com/cobaltcore-dev/cloud-profile-sync/cloudprofilesync/ossync"
)

func (r *Reconciler) reconcileCloudProfile(ctx context.Context, log logr.Logger, mcp *v1alpha1.ManagedCloudProfile) error {
	var cloudProfile gardenerv1beta1.CloudProfile
	cloudProfile.Name = mcp.Name

	base := &mcp.Spec.CloudProfile

	// Shoots are needed to compute protected / referenced versions: for garbage
	// collection, for deprecating excluded-but-referenced versions via the
	// per-image blocklist/allowlist config, and for exempting referenced versions
	// from the stabilization period.
	needShootsForGC := mcp.Spec.GarbageCollection != nil && mcp.Spec.GarbageCollection.Enabled && !mcp.Spec.MachineImagesPaused
	needShootsForConfig := !mcp.Spec.MachineImagesPaused && needShootsToAnyImageUpdate(mcp.Spec.MachineImageUpdates)
	needShootsForK8s := mcp.Spec.KubernetesUpdate != nil
	needShoots := needShootsForGC || needShootsForConfig || needShootsForK8s
	var shoots *gardenerv1beta1.ShootList
	if needShoots {
		shoots = &gardenerv1beta1.ShootList{}
		if err := r.List(ctx, shoots, client.InNamespace(metav1.NamespaceAll)); err != nil {
			return fmt.Errorf("failed to list Shoots: %w", err)
		}
	}

	var imgs []gardenerv1beta1.MachineImage
	var providerConfig *runtime.RawExtension
	// Versions whose expiration date was enforced by the blocklist/allowlist
	// (keyed by expirationDateKey); see carryExpirationDates.
	forcedExpirations := make(map[string]struct{})
	if !mcp.Spec.MachineImagesPaused {
		imgs = base.MachineImages
		providerConfig = base.ProviderConfig

		for _, update := range mcp.Spec.MachineImageUpdates {
			log.V(1).Info("updating machine images", "cloudProfile", cloudProfile.Name)
			nextImgs, nextPC, forced, err := r.prepareMachineImageUpdate(ctx, log, mcp, shoots, imgs, providerConfig, update)
			if err != nil {
				if statusErr := r.markReconcileFailed(ctx, mcp, err); statusErr != nil {
					return statusErr
				}
				return err
			}
			imgs, providerConfig = nextImgs, nextPC
			maps.Copy(forcedExpirations, forced)
		}
	}
	var versions []gardenerv1beta1.ExpirableVersion
	if mcp.Spec.KubernetesUpdate != nil {
		log.V(1).Info("updating kubernetes versions", "cloudProfile", cloudProfile.Name)
		v, err := r.prepareKubernetesUpdate(ctx, log, *mcp.Spec.KubernetesUpdate, shoots)
		if err != nil {
			if statusErr := r.markReconcileFailed(ctx, mcp, err); statusErr != nil {
				return statusErr
			}
			return err
		}
		versions = v
	}

	op, err := controllerutil.CreateOrPatch(ctx, r.Client, &cloudProfile, func() error {
		if err := controllerutil.SetControllerReference(mcp, &cloudProfile, r.Scheme()); err != nil {
			return err
		}
		copyStaticSpecFields(&cloudProfile.Spec, base)

		if mcp.Spec.MachineImagesPaused {
			if len(cloudProfile.Spec.MachineImages) == 0 {
				imgs = deepCopyMachineImages(base.MachineImages)
				providerConfig = base.ProviderConfig.DeepCopy()
			} else {
				imgs = deepCopyMachineImages(cloudProfile.Spec.MachineImages)
				providerConfig = cloudProfile.Spec.ProviderConfig.DeepCopy()
			}
		}
		carryExpirationDates(cloudProfile.Spec.MachineImages, imgs, forcedExpirations)
		cloudProfile.Spec.MachineImages = imgs
		cloudProfile.Spec.ProviderConfig = providerConfig
		if mcp.Spec.KubernetesUpdate != nil {
			cloudProfile.Spec.Kubernetes.Versions = versions
		}
		gardenerv1beta1.SetObjectDefaults_CloudProfile(&cloudProfile)
		return nil
	})
	log.V(1).Info("CloudProfile patch operation", "operation", op)
	if err != nil {
		if statusErr := r.markReconcileFailed(ctx, mcp, err); statusErr != nil {
			return statusErr
		}
		if apierrors.IsInvalid(err) {
			log.Error(err, "CloudProfile is invalid, skipping retry")
			return nil
		}
		return fmt.Errorf("failed to create or patch CloudProfile: %w", err)
	}
	statusErr := r.patchStatusAndCondition(ctx, mcp, v1alpha1.SucceededReconcileStatus, metav1.Condition{
		Type:               CloudProfileAppliedConditionType,
		Status:             metav1.ConditionTrue,
		ObservedGeneration: mcp.Generation,
		Reason:             "Applied",
		Message:            "Generated CloudProfile applied successfully",
	})
	if statusErr != nil {
		return fmt.Errorf("failed to patch ManagedCloudProfile status: %w", statusErr)
	}
	return nil
}

func ValidateMinVersionForUpdate(v string) error {
	if _, err := semver.Parse(v); err != nil {
		return fmt.Errorf("minVersionForUpdate %q is not valid semver: %w", v, err)
	}
	return nil
}

func copyStaticSpecFields(dst *gardenerv1beta1.CloudProfileSpec, src *v1alpha1.CloudProfileSpec) {
	cpu := src.DeepCopy()
	dst.CABundle = cpu.CABundle
	dst.Kubernetes = cpu.Kubernetes
	dst.MachineTypes = cpu.MachineTypes
	dst.Regions = cpu.Regions
	dst.SeedSelector = cpu.SeedSelector
	dst.Type = cpu.Type
	dst.VolumeTypes = cpu.VolumeTypes
	dst.Bastion = cpu.Bastion
	dst.Limits = cpu.Limits
	dst.MachineCapabilities = cpu.MachineCapabilities
	dst.ControlPlane = cpu.ControlPlane
}

// deepCopyMachineImages returns a deep copy of the given machine images so
// in-place edits (e.g. carrying expiration dates) never mutate the shared
// pre-fetched slice across CreateOrPatch retries.
func deepCopyMachineImages(images []gardenerv1beta1.MachineImage) []gardenerv1beta1.MachineImage {
	if images == nil {
		return nil
	}
	out := make([]gardenerv1beta1.MachineImage, len(images))
	for i := range images {
		images[i].DeepCopyInto(&out[i])
	}
	return out
}

func (r *Reconciler) markReconcileFailed(ctx context.Context, mcp *v1alpha1.ManagedCloudProfile, err error) error {
	statusErr := r.patchStatusAndCondition(ctx, mcp, v1alpha1.FailedReconcileStatus, metav1.Condition{
		Type:               CloudProfileAppliedConditionType,
		Status:             metav1.ConditionFalse,
		ObservedGeneration: mcp.Generation,
		Reason:             "ApplyFailed",
		Message:            truncateConditionMessage(fmt.Sprintf("Failed to apply CloudProfile: %s", err)),
	})
	if statusErr != nil {
		return fmt.Errorf("failed to patch ManagedCloudProfile status: %w", statusErr)
	}
	return nil
}

func (r *Reconciler) prepareMachineImageUpdate(
	ctx context.Context,
	log logr.Logger,
	mcp *v1alpha1.ManagedCloudProfile,
	shoots *gardenerv1beta1.ShootList,
	baseImages []gardenerv1beta1.MachineImage,
	baseProviderConfig *runtime.RawExtension,
	update v1alpha1.MachineImageUpdate,
) ([]gardenerv1beta1.MachineImage, *runtime.RawExtension, map[string]struct{}, error) {

	if update.MinVersionForUpdate != nil {
		if err := ValidateMinVersionForUpdate(*update.MinVersionForUpdate); err != nil {
			return nil, nil, nil, err
		}
	}
	lifecycle, err := ossync.NewImageLifecycle(log, update.Config, update.ImageName,
		referencedVersions(shoots, mcp.Name, update.ImageName), time.Now())
	if err != nil {
		return nil, nil, nil, err
	}
	// The lifecycle's tag filter lets the source skip excluded tags before
	// fetching their manifests; FilterByBlocklist below remains authoritative.
	// The source logs without knowing which machine image it serves, so give it
	// a logger that carries the image name.
	source, err := r.selectSource(ctx, log.WithValues("image", update.ImageName), update.Source, lifecycle.TagFilter())
	if err != nil {
		return nil, nil, nil, err
	}
	enrichers, err := enrichersFor(update)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("failed to initialize enrichment: %w", err)
	}
	provider, err := selectProvider(update, r.EnableCapabilities)
	if err != nil {
		return nil, nil, nil, err
	}
	gcFilter, err := r.buildGCFilter(mcp, shoots, update)
	if err != nil {
		// Garbage collection is best-effort: an invalid GC config must not block
		// the rest of the reconcile. Fall back to no GC filtering.
		log.Error(err, "skipping garbage collection for machine image", "image", update.ImageName)
		gcFilter = nil
	}

	updater := ossync.ImageUpdater{
		Log:                 log,
		Source:              source,
		Enrichers:           enrichers,
		Provider:            provider,
		ImageName:           update.ImageName,
		EnableCapabilities:  r.EnableCapabilities,
		MinVersionForUpdate: update.MinVersionForUpdate,
		UpdateStrategy:      update.UpdateStrategy,
		Filter:              gcFilter,
	}

	sourceImages, err := updater.Fetch(ctx)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("fetching machine images failed: %w", err)
	}

	sourceImages = lifecycle.FilterByStabilization(sourceImages)
	sourceImages = lifecycle.FilterByBlocklist(sourceImages)
	forced := forcedExpirationKeys(update.ImageName, sourceImages)

	images, providerConfig, err := updater.Apply(mcp.Spec.CloudProfile.MachineCapabilities, baseImages, baseProviderConfig, sourceImages)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("applying machine images failed: %w", err)
	}
	versionCount := 0
	for _, img := range images {
		if img.Name == update.ImageName {
			versionCount = len(img.Versions)
		}
	}
	log.Info("prepared machine image update", "image", update.ImageName, "sourceImages", len(sourceImages), "versions", versionCount)
	return images, providerConfig, forced, nil
}

// forcedExpirationKeys returns the expirationDateKeys of all versions the
// lifecycle force-expired. Both the registry tag and the clean semantic version
// are included, since both end up as entries in the CloudProfile.
func forcedExpirationKeys(imageName string, images []ossync.SourceImage) map[string]struct{} {
	keys := make(map[string]struct{})
	for _, img := range images {
		if !img.ForceExpire {
			continue
		}
		keys[expirationDateKey(imageName, img.Version)] = struct{}{}
		if img.CleanVersion != "" {
			keys[expirationDateKey(imageName, img.CleanVersion)] = struct{}{}
		}
	}
	return keys
}

func needShootsToAnyImageUpdate(updates []v1alpha1.MachineImageUpdate) bool {
	for _, update := range updates {
		c := update.Config
		if c == nil {
			continue
		}
		if len(c.BlockedVersions) > 0 || len(c.AllowedVersionPatterns) > 0 {
			return true
		}
		if c.Classification != nil && c.Classification.StabilizationPeriod != nil {
			return true
		}
	}
	return false
}

func (r *Reconciler) prepareKubernetesUpdate(ctx context.Context, log logr.Logger, cfg v1alpha1.KubernetesVersionUpdateConfig, shoots *gardenerv1beta1.ShootList) ([]gardenerv1beta1.ExpirableVersion, error) {
	var source k8ssync.KubernetesVersionSource
	var err error
	switch {
	case cfg.LandscapeSetup != nil:
		source, err = r.landscapeSetupSource(ctx, *cfg.LandscapeSetup, log)
		if err != nil {
			return nil, fmt.Errorf("getting landscape setup source: %w", err)
		}
	default:
		return nil, errors.New("no kubernetes version source configured")
	}

	gardenerVersion, err := gardenerVersionFromShoots(shoots.Items)
	if err != nil {
		if !errors.Is(err, ErrNoShoots) {
			return nil, fmt.Errorf("resolving Gardener version: %w", err)
		}
		log.V(1).Info("no shoots with Gardener version found, falling back to latest RBSC tag")
	}

	updater := k8ssync.NewKubernetesVersionUpdater(source, cfg.ExpirationThreshold.Duration)
	fetched, err := updater.Fetch(ctx, gardenerVersion)
	if err != nil {
		return nil, fmt.Errorf("fetching kubernetes versions failed: %w", err)
	}
	versions, err := updater.Apply(fetched)
	if err != nil {
		return nil, fmt.Errorf("applying kubernetes versions failed: %w", err)
	}
	return versions, nil
}

func carryExpirationDates(existing, next []gardenerv1beta1.MachineImage, forced map[string]struct{}) {
	stored := make(map[string]*metav1.Time)
	for _, img := range existing {
		for _, v := range img.Versions {
			if v.ExpirationDate != nil { //nolint:staticcheck // legacy fields; Lifecycle needs the VersionClassificationLifecycle feature gate
				stored[expirationDateKey(img.Name, v.Version)] = v.ExpirationDate //nolint:staticcheck // legacy fields; Lifecycle needs the VersionClassificationLifecycle feature gate
			}
		}
	}
	for i := range next {
		img := &next[i]
		for j := range img.Versions {
			v := &img.Versions[j]
			isDeprecated := v.Classification != nil && *v.Classification == gardenerv1beta1.ClassificationDeprecated //nolint:staticcheck // legacy fields; Lifecycle needs the VersionClassificationLifecycle feature gate
			if !isDeprecated {
				continue
			}
			key := expirationDateKey(img.Name, v.Version)
			exp, ok := stored[key]
			if !ok {
				continue
			}
			if _, isForced := forced[key]; isForced {
				exp = ossync.EarliestTime(exp, v.ExpirationDate) //nolint:staticcheck // legacy fields; Lifecycle needs the VersionClassificationLifecycle feature gate
			}
			v.ExpirationDate = exp //nolint:staticcheck // legacy fields; Lifecycle needs the VersionClassificationLifecycle feature gate
		}
	}
}
