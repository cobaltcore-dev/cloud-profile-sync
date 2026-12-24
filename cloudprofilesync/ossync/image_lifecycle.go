// SPDX-FileCopyrightText: 2025 SAP SE or an SAP affiliate company
// SPDX-License-Identifier: Apache-2.0

package ossync

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/blang/semver/v4"
	gardenerv1beta1 "github.com/gardener/gardener/pkg/apis/core/v1beta1"
	"github.com/go-logr/logr"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/cobaltcore-dev/cloud-profile-sync/api/v1alpha1"
)

// ImageLifecycle applies the version classification pipeline to the source
// images fetched for a single machine image before they are written into the CloudProfile.
type ImageLifecycle struct {
	// Log receives lifecycle decisions (force-deprecations, skipped patterns,
	// fully excluded images). A zero Logger discards output.
	Log logr.Logger
	// Config holds the blocklist / allowlist for this image.
	Config *v1alpha1.MachineImageConfig
	// ImageName is the machine image this lifecycle applies to (for logging).
	ImageName string
	// Referenced is the set of versions referenced by a Shoot, in normalized
	// SourceImage.Version space (as returned by referencedVersions). An excluded
	// version in this set is deprecated rather than dropped. Keys are matched
	// against both Version and CleanVersion.
	Referenced map[string]struct{}
	// Now is the timestamp stamped as the expiration date on force-deprecated
	// versions. Injected so the behavior is deterministic in tests.
	Now time.Time
}

func (il *ImageLifecycle) stabilizationEnabled() bool {
	return il.Config != nil && il.Config.Classification != nil &&
		il.Config.Classification.StabilizationPeriod != nil && il.Config.Classification.StabilizationPeriod.Duration > 0
}

// FilterByStabilization withholds versions that were published less than the
// configured StabilizationPeriod ago, so a landscape can lag the registry by a
// fixed delay. It is a no-op when the period is unset or not positive.
//
// A version referenced by a Shoot is always kept so a Shoot never loses sight of
// its image. Versions already present in the CloudProfile are unaffected by
// withholding: the updater only upserts, it never removes. Every image has a
// PublishedAt (guaranteed by every Source); should one be missing anyway,
// it is withheld rather than admitted unaged.
func (il *ImageLifecycle) FilterByStabilization(images []SourceImage) []SourceImage {
	if !il.stabilizationEnabled() {
		return images
	}
	period := il.Config.Classification.StabilizationPeriod.Duration

	cutoff := il.Now.Add(-period)
	kept := make([]SourceImage, 0, len(images))
	tooYoungKept := 0
	for _, img := range images {
		tooYoung := img.PublishedAt.IsZero() || img.PublishedAt.After(cutoff)
		if tooYoung && il.isReferenced(img) {
			tooYoungKept++
		}
		if tooYoung && !il.isReferenced(img) {
			il.Log.V(1).Info("withholding version within stabilization period", "image", il.ImageName,
				"version", img.effectiveVersion(), "publishedAt", img.PublishedAt, "stabilizationPeriod", period.String())
			continue
		}
		kept = append(kept, img)
	}
	LogFilterStep(il.Log, "stabilization", len(images), len(kept), "image", il.ImageName,
		"stabilizationPeriod", period.String(), "keptBecauseReferenced", tooYoungKept)
	return kept
}

// FilterByBlocklist removes versions that are blocked or do not match the
// allowlist. A version that is excluded but still referenced by a Shoot is not
// dropped: it is kept with Classification force-set to Deprecated and
// ExpirationDate set to Now, so Gardener force-migrates the referencing Shoots
// at their next maintenance window. Excluded-and-unreferenced versions are
// removed entirely.
func (il *ImageLifecycle) FilterByBlocklist(images []SourceImage) []SourceImage {
	if il.Config == nil || (len(il.Config.BlockedVersions) == 0 && len(il.Config.AllowedVersionPatterns) == 0) {
		return images
	}

	blocked := make(map[string]struct{}, len(il.Config.BlockedVersions))
	for _, v := range il.Config.BlockedVersions {
		blocked[NormalizeTag(v)] = struct{}{}
	}

	patterns := make(versionPatterns, 0, len(il.Config.AllowedVersionPatterns))
	for _, p := range il.Config.AllowedVersionPatterns {
		vp, err := parseVersionPattern(p)
		if err != nil {
			il.Log.Error(err, "ignoring invalid allowed version pattern", "image", il.ImageName, "pattern", p)
			continue
		}
		patterns = append(patterns, vp)
	}

	kept := make([]SourceImage, 0, len(images))
	forceDeprecated := 0
	for _, img := range images {
		if isIncluded(img, blocked, patterns) {
			kept = append(kept, img)
			continue
		}
		if !il.isReferenced(img) {
			continue
		}
		il.Log.Info("shoot-referenced version was force-deprecated by blocklist/allowlist",
			"image", il.ImageName, "version", img.effectiveVersion())
		kept = append(kept, il.deprecatedImage(img))
		forceDeprecated++
	}
	LogFilterStep(il.Log, "blocklist-allowlist", len(images), len(kept), "image", il.ImageName,
		"blockedVersions", len(il.Config.BlockedVersions), "allowedVersionPatterns", len(il.Config.AllowedVersionPatterns),
		"forceDeprecated", forceDeprecated)
	if len(kept) == 0 && len(images) > 0 {
		il.Log.Info("all versions excluded by blocklist/allowlist; nothing written for this image",
			"image", il.ImageName)
	}
	return kept
}

// isReferenced reports whether the image's Version or CleanVersion is referenced
// by a Shoot.
func (il *ImageLifecycle) isReferenced(img SourceImage) bool {
	if _, ok := il.Referenced[img.Version]; ok {
		return true
	}
	if img.CleanVersion != "" {
		if _, ok := il.Referenced[img.CleanVersion]; ok {
			return true
		}
	}
	return false
}

func (il *ImageLifecycle) deprecatedImage(img SourceImage) SourceImage {
	img.Classification = new(gardenerv1beta1.ClassificationDeprecated)
	img.ExpirationDate = &metav1.Time{Time: il.Now}
	img.ForceExpire = true
	return img
}

// isIncluded reports whether an image is admitted: it is not blocked and, when
// an allowlist is configured, matches at least one allowed pattern.
func isIncluded(img SourceImage, blocked map[string]struct{}, patterns versionPatterns) bool {
	if _, ok := blocked[img.Version]; ok {
		return false
	}
	if img.CleanVersion != "" {
		if _, ok := blocked[img.CleanVersion]; ok {
			return false
		}
	}
	return len(patterns) == 0 || patterns.matches(img.effectiveVersion())
}

// versionPatterns is a set of allowed version patterns.
type versionPatterns []versionPattern

func (vps versionPatterns) matches(version string) bool {
	parsed, err := semver.ParseTolerant(version)
	if err != nil {
		return false
	}
	for _, vp := range vps {
		if vp.matches(parsed) {
			return true
		}
	}
	return false
}

// versionPattern is a glob-style match over semantic version components. Each of
// major/minor/patch is either a fixed value or a wildcard. Trailing components
// omitted from the pattern are treated as wildcards, so "2150" and "2150.*" both
// mean "major == 2150, any minor, any patch".
type versionPattern struct {
	major, minor, patch patternComponent
}

type patternComponent struct {
	wildcard bool
	value    int
}

// parseVersionPattern parses a pattern such as "2150.*" or "2150.1.0" into a
// versionPattern. Only "*" and non-negative integers are accepted per component;
// at most three components are allowed.
func parseVersionPattern(pattern string) (versionPattern, error) {
	trimmed := strings.TrimSpace(pattern)
	if trimmed == "" {
		return versionPattern{}, errors.New("pattern is empty")
	}
	parts := strings.Split(trimmed, ".")
	if len(parts) > 3 {
		return versionPattern{}, errors.New("pattern has more than three components")
	}
	// Default omitted trailing components to wildcards.
	vp := versionPattern{
		major: patternComponent{wildcard: true},
		minor: patternComponent{wildcard: true},
		patch: patternComponent{wildcard: true},
	}
	targets := []*patternComponent{&vp.major, &vp.minor, &vp.patch}
	for i, part := range parts {
		comp, err := parsePatternComponent(part)
		if err != nil {
			return versionPattern{}, err
		}
		*targets[i] = comp
	}
	return vp, nil
}

func parsePatternComponent(part string) (patternComponent, error) {
	if part == "*" {
		return patternComponent{wildcard: true}, nil
	}
	value, err := strconv.Atoi(part)
	if err != nil || value < 0 || part != strconv.Itoa(value) {
		return patternComponent{}, fmt.Errorf("component %q is neither %q nor a non-negative integer", part, "*")
	}
	return patternComponent{value: value}, nil
}

func (p versionPattern) matches(v semver.Version) bool {
	return p.major.matches(v.Major) && p.minor.matches(v.Minor) && p.patch.matches(v.Patch)
}

func (c patternComponent) matches(v uint64) bool {
	return c.wildcard || uint64(c.value) == v //nolint:gosec // value is validated to be non-negative in parsePatternComponent
}
