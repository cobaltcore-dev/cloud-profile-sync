// SPDX-FileCopyrightText: 2025 SAP SE or an SAP affiliate company
// SPDX-License-Identifier: Apache-2.0
package controllers

import (
	"cmp"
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
	"github.com/cobaltcore-dev/cloud-profile-sync/cloudprofilesync/ossync/provider/ironcore"
	osprovider "github.com/cobaltcore-dev/cloud-profile-sync/cloudprofilesync/ossync/provider/openstack"
	"github.com/cobaltcore-dev/cloud-profile-sync/cloudprofilesync/ossync/source/glance"
	"github.com/cobaltcore-dev/cloud-profile-sync/cloudprofilesync/ossync/source/oci"
	"github.com/cobaltcore-dev/cloud-profile-sync/cloudprofilesync/ossync/source/oci/pushtimes/keppel"
)

// selectSource constructs the machine image Source configured on the update.
func (r *Reconciler) selectSource(ctx context.Context, log logr.Logger, src v1alpha1.MachineImageUpdateSource) (ossync.Source, error) {
	switch {
	case src.OCI != nil:
		return r.newOCISource(ctx, log, src.OCI)
	case src.Glance != nil:
		return r.newGlanceSource(ctx, log, src.Glance)
	default:
		return nil, errors.New("no machine images source configured")
	}
}

func (r *Reconciler) newOCISource(ctx context.Context, log logr.Logger, src *v1alpha1.OCI) (ossync.Source, error) {
	password, err := r.getCredential(ctx, src.Password)
	if err != nil {
		return nil, err
	}
	pushTimeFetcher, err := pushTimesFor(src)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize push time fetcher: %w", err)
	}

	params := ocirepo.Params{
		Registry:   src.Registry,
		Repository: src.Repository,
		Username:   src.Username,
		Password:   string(password),
		Insecure:   src.Insecure,
	}
	source, err := oci.NewOCI(params, 1, log, src.FeatureToCapabilityMap, src.ImageFilter, pushTimeFetcher)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize OCI source: %w", err)
	}
	return source, nil
}

// pushTimesFor returns the implementation that supplies the publish time of the
// images of an OCI source. Without a publishedAt config that is Keppel, with the
// registry of the source as API host. Every OCI machine image source is dated:
// Keppel is the only implementation for now.
func pushTimesFor(src *v1alpha1.OCI) (oci.PushTimeFetcher, error) {
	apiHost := src.Registry

	if src.PublishedAt != nil {
		switch src.PublishedAt.Type {
		case "", v1alpha1.PublishedAtKeppel:
			if src.PublishedAt.Keppel != nil {
				apiHost = cmp.Or(src.PublishedAt.Keppel.APIHost, apiHost)
			}

			return keppel.NewPushTimes(apiHost, src.Repository, src.Insecure), nil
		default:
			return nil, fmt.Errorf("unsupported publishedAt type %q", src.PublishedAt.Type)
		}
	}

	return keppel.NewPushTimes(apiHost, src.Repository, src.Insecure), nil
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
