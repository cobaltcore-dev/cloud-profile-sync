// SPDX-FileCopyrightText: 2025 SAP SE or an SAP affiliate company
// SPDX-License-Identifier: Apache-2.0
package controllers

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/blang/semver/v4"
	gardenerv1beta1 "github.com/gardener/gardener/pkg/apis/core/v1beta1"
	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/cobaltcore-dev/cloud-profile-sync/api/v1alpha1"
	"github.com/cobaltcore-dev/cloud-profile-sync/cloudprofilesync/k8ssync"
	"github.com/cobaltcore-dev/cloud-profile-sync/cloudprofilesync/k8ssync/source/landscape"
	"github.com/cobaltcore-dev/cloud-profile-sync/cloudprofilesync/ocirepo"
	"github.com/cobaltcore-dev/cloud-profile-sync/cloudprofilesync/ossync"
	"github.com/cobaltcore-dev/cloud-profile-sync/cloudprofilesync/ossync/enrichment/keppel"
	"github.com/cobaltcore-dev/cloud-profile-sync/cloudprofilesync/ossync/provider/ironcore"
	osprovider "github.com/cobaltcore-dev/cloud-profile-sync/cloudprofilesync/ossync/provider/openstack"
	"github.com/cobaltcore-dev/cloud-profile-sync/cloudprofilesync/ossync/source/glance"
	"github.com/cobaltcore-dev/cloud-profile-sync/cloudprofilesync/ossync/source/oci"
)

// selectSource constructs the machine image Source configured on the update.
//
// tagFilter, when non-nil, lets an OCI source skip tags before fetching their
// manifests. Sources without a tag listing stage ignore it.
func (r *Reconciler) selectSource(ctx context.Context, log logr.Logger, src v1alpha1.MachineImageUpdateSource, tagFilter ossync.TagFilter) (ossync.Source, error) {
	switch {
	case src.OCI != nil:
		return r.newOCISource(ctx, log, src.OCI, tagFilter)
	case src.Glance != nil:
		return r.newGlanceSource(ctx, log, src.Glance)
	default:
		return nil, errors.New("no machine images source configured")
	}
}

func (r *Reconciler) newOCISource(ctx context.Context, log logr.Logger, src *v1alpha1.OCI, tagFilter ossync.TagFilter) (ossync.Source, error) {
	password, err := r.getCredential(ctx, src.Password)
	if err != nil {
		return nil, err
	}
	params := ocirepo.Params{
		Registry:   src.Registry,
		Repository: src.Repository,
		Username:   src.Username,
		Password:   string(password),
		Insecure:   src.Insecure,
	}

	source, err := oci.NewOCI(params, 1, log, src.FeatureToCapabilityMap, src.ImageFilter, tagFilter)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize OCI source: %w", err)
	}

	return source, nil
}

// enrichersFor builds one enricher per enrichment entry, in order.
func enrichersFor(update v1alpha1.MachineImageUpdate) ([]ossync.Enricher, error) {
	if update.Source.OCI != nil && len(update.Enrichment) == 0 {
		return nil, errors.New("an OCI source needs at least one enrichment: it supplies the publish time of the images")
	}
	enrichers := make([]ossync.Enricher, 0, len(update.Enrichment))
	for i, entry := range update.Enrichment {
		switch {
		case entry.Keppel != nil:
			enrichers = append(enrichers, keppel.New(entry.Keppel))
		default:
			return nil, fmt.Errorf("enrichment %d: no provider is set", i+1)
		}
	}
	return enrichers, nil
}

func (r *Reconciler) newGlanceSource(ctx context.Context, log logr.Logger, g *v1alpha1.GlanceSource) (ossync.Source, error) {
	password, err := r.getCredential(ctx, g.PasswordSecret)
	if err != nil {
		return nil, err
	}
	source, err := glance.NewGlance(glance.GlanceParams{
		AuthURLFormat:     g.AuthURLFormat,
		Regions:           g.Regions,
		NamePrefix:        g.NamePrefix,
		KeepLatest:        g.KeepLatest,
		VersionOffset:     g.VersionOffset,
		ExcludedSuffixes:  g.ExcludedSuffixes,
		RequireAllRegions: g.RequireAllRegions,
		Parallel:          g.Parallel,
		ProjectName:       g.ProjectName,
		ProjectDomainName: g.ProjectDomainName,
		Username:          g.Username,
		UserDomainName:    g.UserDomainName,
		Password:          string(password),
	}, log)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize Glance source: %w", err)
	}
	return source, nil
}

// selectProvider constructs the machine image Provider configured on the update.
func selectProvider(update v1alpha1.MachineImageUpdate, enableCapabilities bool) (ossync.Provider, error) {
	switch {
	case update.Provider.IroncoreMetal != nil:
		return &ironcore.IroncoreProvider{
			Registry:           update.Provider.IroncoreMetal.Registry,
			Repository:         update.Provider.IroncoreMetal.Repository,
			ImageName:          update.ImageName,
			EnableCapabilities: enableCapabilities,
		}, nil
	case update.Provider.OpenStack != nil:
		return &osprovider.OpenStackProvider{
			ImageName:          update.ImageName,
			EnableCapabilities: enableCapabilities,
		}, nil
	default:
		return nil, errors.New("no known provider configured")
	}
}

func (r *Reconciler) getCredential(ctx context.Context, ref v1alpha1.SecretReference) ([]byte, error) {
	if ref.Name == "" {
		return nil, nil
	}
	var secret corev1.Secret
	if err := r.Get(ctx, types.NamespacedName{Name: ref.Name, Namespace: ref.Namespace}, &secret); err != nil {
		return nil, fmt.Errorf("failed to get secret: %w", err)
	}
	data, ok := secret.Data[ref.Key]
	if !ok {
		return nil, fmt.Errorf("secret %s/%s does not have key %s", ref.Namespace, ref.Name, ref.Key)
	}
	return data, nil
}

func (r *Reconciler) landscapeSetupSource(ctx context.Context, ls v1alpha1.LandscapeSetup, log logr.Logger) (k8ssync.KubernetesVersionSource, error) {
	ociPassword, err := r.getCredential(ctx, ls.OCI.Password)
	if err != nil {
		return nil, fmt.Errorf("getting oci password: %w", err)
	}
	ociParams := ocirepo.Params{
		Registry:   ls.OCI.Registry,
		Repository: ls.OCI.Repository,
		Username:   ls.OCI.Username,
		Password:   string(ociPassword),
		Insecure:   ls.OCI.Insecure,
	}
	landscapeSource, err := landscape.NewLandscapeKubernetesSource(ociParams, ls.Provider, log)
	if err != nil {
		return nil, fmt.Errorf("initializing landscape source: %w", err)
	}
	return landscapeSource, nil
}

// ErrNoShoots is returned by gardenerVersionFromShoots when no shoots with a
// Gardener version are found. Callers can check for this to apply a fallback.
var ErrNoShoots = errors.New("no Gardener version found in any shoot")

// gardenerVersionFromShoots returns the minimum Gardener version across all
// shoots. Using the minimum ensures we never expose Kubernetes versions whose
// imageVectorOverwrite hasn't been deployed to every seed yet (which can happen
// during a rolling Gardener update where different seeds are at different versions).
func gardenerVersionFromShoots(shoots []gardenerv1beta1.Shoot) (*string, error) {
	versionSet := make(map[string]struct{})
	for _, s := range shoots {
		if s.Status.Gardener.Version == "" {
			continue
		}

		versionSet[s.Status.Gardener.Version] = struct{}{}
	}

	type entry struct {
		raw string
		ver semver.Version
	}
	entries := make([]entry, 0, len(versionSet))
	for raw := range versionSet {
		v, err := semver.ParseTolerant(raw)
		if err != nil {
			continue
		}
		entries = append(entries, entry{raw: raw, ver: v})
	}

	if len(entries) == 0 {
		return nil, ErrNoShoots
	}

	slices.SortFunc(entries, func(a, b entry) int { return a.ver.Compare(b.ver) })

	return &entries[0].raw, nil
}

const maxConditionMessageLen = 32768

func expirationDateKey(imageName, version string) string {
	return imageName + "/" + version
}

func truncateConditionMessage(msg string) string {
	if len(msg) <= maxConditionMessageLen {
		return msg
	}
	const suffix = "...[truncated]"
	return msg[:maxConditionMessageLen-len(suffix)] + suffix
}

// referencedVersions returns the versions of the machine image that Shoots of the
// CloudProfile use, normalized like SourceImage.Version.
func referencedVersions(shoots *gardenerv1beta1.ShootList, cloudProfileName, imageName string) map[string]struct{} {
	referenced := make(map[string]struct{})
	// shoots is nil when nothing needs them (machine images paused or not
	// configured, and no Kubernetes update).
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
