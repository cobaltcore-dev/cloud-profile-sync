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
//
// Build it with NewImageLifecycle, which validates and compiles the blocklist /
// allowlist. A zero-value ImageLifecycle filters nothing.
type ImageLifecycle struct {
	// Log receives lifecycle decisions (force-deprecations, fully excluded
	// images). A zero Logger discards output.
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

	// rules is the compiled form of Config, set by NewImageLifecycle.
	rules lifecycleRules
}

// NewImageLifecycle builds an ImageLifecycle for one machine image. It compiles
// the blocklist / allowlist in config (which may be nil) and returns an error
// naming every allowed version pattern that is malformed, instead of silently
// ignoring it: an ignored pattern would widen the allowlist, and an allowlist
// made only of ignored patterns would admit every version.
func NewImageLifecycle(log logr.Logger, config *v1alpha1.MachineImageConfig, imageName string, referenced map[string]struct{}, now time.Time) (*ImageLifecycle, error) {
	rules, err := compileRules(config)
	if err != nil {
		return nil, fmt.Errorf("machine image %q: %w", imageName, err)
	}
	return &ImageLifecycle{
		Log:        log,
		Config:     config,
		ImageName:  imageName,
		Referenced: referenced,
		Now:        now,
		rules:      rules,
	}, nil
}

// lifecycleRules is the compiled form of the blocklist / allowlist.
type lifecycleRules struct {
	// blocked holds the blocked versions in normalized (SourceImage.Version) space.
	blocked map[string]struct{}
	// patterns holds the parsed allowlist entries (OR of ANDs).
	patterns versionPatterns
	// configured reports whether a blocklist or allowlist is set at all.
	configured bool
}

func compileRules(config *v1alpha1.MachineImageConfig) (lifecycleRules, error) {
	if config == nil || (len(config.BlockedVersions) == 0 && len(config.AllowedVersionPatterns) == 0) {
		return lifecycleRules{}, nil
	}
	r := lifecycleRules{
		configured: true,
		blocked:    make(map[string]struct{}, len(config.BlockedVersions)),
		patterns:   make(versionPatterns, 0, len(config.AllowedVersionPatterns)),
	}
	for _, v := range config.BlockedVersions {
		r.blocked[NormalizeTag(v)] = struct{}{}
	}
	var errs []error
	for _, p := range config.AllowedVersionPatterns {
		all, err := parseVersionPatternAll(p)
		if err != nil {
			errs = append(errs, fmt.Errorf("invalid allowed version pattern %q: %w", p, err))
			continue
		}
		r.patterns = append(r.patterns, all)
	}
	if err := errors.Join(errs...); err != nil {
		return lifecycleRules{}, err
	}
	return r, nil
}

func (il *ImageLifecycle) stabilizationEnabled() bool {
	return il.Config != nil && il.Config.Classification != nil &&
		il.Config.Classification.StabilizationPeriod != nil && il.Config.Classification.StabilizationPeriod.Duration > 0
}

// FilterByStabilization withholds versions published less than the configured
// StabilizationPeriod ago, and is a no-op when it is unset or not positive. A
// version a Shoot references is always kept.
func (il *ImageLifecycle) FilterByStabilization(images []SourceImage) []SourceImage {
	if !il.stabilizationEnabled() {
		return images
	}
	period := il.Config.Classification.StabilizationPeriod.Duration

	cutoff := il.Now.Add(-period)
	kept := make([]SourceImage, 0, len(images))
	tooYoungKept := 0
	for _, img := range images {
		if img.PublishedAt.IsZero() || img.PublishedAt.After(cutoff) {
			if !il.isReferenced(img) {
				il.Log.V(1).Info("withholding version within stabilization period", "image", il.ImageName,
					"version", img.effectiveVersion(), "publishedAt", img.PublishedAt, "stabilizationPeriod", period.String())
				continue
			}
			tooYoungKept++
		}
		kept = append(kept, img)
	}
	LogFilterStep(il.Log, "stabilization", len(images), len(kept), "image", il.ImageName,
		"stabilizationPeriod", period.String(), "keptBecauseReferenced", tooYoungKept)
	return kept
}

// FilterByBlocklist removes versions that are blocked or do not match the
// allowlist. A version that is excluded but still referenced by a Shoot is not
// dropped: it is kept and marked ForceExpire, so that Classify deprecates it with
// an expiration date of Now and Gardener force-migrates the referencing Shoots
// at their next maintenance window. Excluded-and-unreferenced versions are
// removed entirely.
func (il *ImageLifecycle) FilterByBlocklist(images []SourceImage) []SourceImage {
	rules := &il.rules
	if !rules.configured {
		return images
	}

	kept := make([]SourceImage, 0, len(images))
	forceDeprecated := 0
	for _, img := range images {
		if isIncluded(img, rules.blocked, rules.patterns) {
			kept = append(kept, img)
			continue
		}
		if !il.isReferenced(img) {
			continue
		}
		il.Log.Info("shoot-referenced version was force-deprecated by blocklist/allowlist",
			"image", il.ImageName, "version", img.effectiveVersion())
		img.ForceExpire = true
		kept = append(kept, img)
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

// versionGroup collects the source images that share one effective version (for
// example the OCI tags of several flavors of the same CleanVersion). They are
// classified together, because Apply writes one CloudProfile entry per version.
type versionGroup struct {
	version semver.Version
	// parsed is false when the version is not valid semver; such a group is never
	// superseded.
	parsed bool
	// publishedAt is the earliest publish time among the group's images.
	publishedAt time.Time
	referenced  bool
}

// Classify assigns the lifecycle state of every version and removes the versions
// that have run out. It is pure: the result depends only on the images and on the
// lifecycle's Config, Referenced and Now, and the input is not modified.
//
// The expiration date of a version is
//
//	publishedAt + stabilizationPeriod + maxSupportedAge
//
// where publishedAt is the earliest publish time among the images of that version.
// It does not depend on when a version was first seen, so it is the same on every
// reconcile. Versions are grouped by semantic major (for GardenLinux the major is
// date based, e.g. 1877, 2150, 2262). Within a major, only the latest version
// (highest minor, then highest patch) is active; every older one is superseded.
//
//   - expired and not referenced by a Shoot: removed from the result;
//   - expired and referenced: Deprecated, with the (past) expiration date, which
//     makes Gardener treat it as expired. ClassificationExpired itself is rejected
//     by Gardener unless the VersionClassificationLifecycle feature gate is on.
//     The image is marked ForceExpire, so an earlier date already in the
//     CloudProfile is kept, like for a blocked version;
//   - superseded: Deprecated, with the expiration date;
//   - otherwise: Supported, with the expiration date.
//
// Images marked ForceExpire by FilterByBlocklist (excluded, but still used by a
// Shoot) are Deprecated with an expiration date of Now. They do not take part in
// the choice of the active version, so blocking the newest one does not demote
// the next one.
func (il *ImageLifecycle) Classify(images []SourceImage) []SourceImage {
	maxAge := v1alpha1.DefaultMaxSupportedAge
	var stabilization time.Duration
	if c := il.classificationConfig(); c != nil {
		if c.MaxSupportedAge != nil && c.MaxSupportedAge.Duration > 0 {
			maxAge = c.MaxSupportedAge.Duration
		}
		if c.StabilizationPeriod != nil && c.StabilizationPeriod.Duration > 0 {
			stabilization = c.StabilizationPeriod.Duration
		}
	}

	groups := buildVersionGroups(images, il)
	activeVersions := activeForEachMajor(groups)

	classified := make([]SourceImage, 0, len(images))
	var supported, deprecated, expiredKept, pruned int
	for _, img := range images {
		if img.ForceExpire {
			// Excluded by the blocklist/allowlist, but still used by a Shoot: expire
			// it now so Gardener migrates the Shoots at their next maintenance window.
			img.Classification = new(gardenerv1beta1.ClassificationDeprecated)
			img.ExpirationDate = &metav1.Time{Time: il.Now}
			classified = append(classified, img)
			continue
		}
		g := groups[img.effectiveVersion()]
		if g.publishedAt.IsZero() {
			// Fetch rejects undated images, so this only guards against a caller
			// that skipped it. Without a publish time there is no expiry to compute.
			il.Log.Info("not classifying version without a publish time", "image", il.ImageName, "version", img.effectiveVersion())
			supported++
			img.Classification = new(gardenerv1beta1.ClassificationSupported)
			classified = append(classified, img)
			continue
		}

		expiry := g.publishedAt.Add(stabilization + maxAge)
		expired := !il.Now.Before(expiry)
		superseded := g.parsed && g.version.LT(activeVersions[g.version.Major])

		switch {
		case expired && !g.referenced:
			pruned++
			continue
		case expired:
			expiredKept++
			img.Classification = new(gardenerv1beta1.ClassificationDeprecated)
			img.ForceExpire = true
		case superseded:
			deprecated++
			img.Classification = new(gardenerv1beta1.ClassificationDeprecated)
		default:
			supported++
			img.Classification = new(gardenerv1beta1.ClassificationSupported)
		}
		img.ExpirationDate = &metav1.Time{Time: expiry}
		classified = append(classified, img)
	}

	LogFilterStep(il.Log, "classification", len(images), len(classified), "image", il.ImageName,
		"maxSupportedAge", maxAge.String(), "stabilizationPeriod", stabilization.String(),
		"supported", supported, "deprecated", deprecated, "expiredKeptBecauseReferenced", expiredKept)
	return classified
}

func buildVersionGroups(images []SourceImage, il *ImageLifecycle) map[string]*versionGroup {
	groups := make(map[string]*versionGroup)
	for _, img := range images {
		if img.ForceExpire {
			continue
		}
		key := img.effectiveVersion()
		g, ok := groups[key]
		if !ok {
			g = &versionGroup{}
			g.version, g.parsed = parseVersion(key)
			groups[key] = g
		}
		if !img.PublishedAt.IsZero() && (g.publishedAt.IsZero() || img.PublishedAt.Before(g.publishedAt)) {
			g.publishedAt = img.PublishedAt
		}
		g.referenced = g.referenced || il.isReferenced(img)
	}

	return groups
}

// The active version of each major is the latest one. Versions that only
// differ in build metadata compare equal and are all active.
func activeForEachMajor(groups map[string]*versionGroup) map[uint64]semver.Version {
	active := make(map[uint64]semver.Version)
	for _, g := range groups {
		if !g.parsed {
			continue
		}
		if cur, ok := active[g.version.Major]; !ok || g.version.GT(cur) {
			active[g.version.Major] = g.version
		}
	}

	return active
}

func (il *ImageLifecycle) classificationConfig() *v1alpha1.ClassificationConfig {
	if il.Config == nil {
		return nil
	}
	return il.Config.Classification
}

// parseVersion parses a version tolerantly (e.g. "1921.0"); ok is false when it
// is not valid semver.
func parseVersion(version string) (semver.Version, bool) {
	v, err := semver.ParseTolerant(version)
	return v, err == nil
}

// TagFilter returns a TagFilter that applies the blocklist / allowlist to raw
// registry tags, so a source can skip the manifest fetch of tags that
// FilterByBlocklist would exclude anyway.
//
// A tag only carries its version in the tag text (e.g. "2254.0.0-baremetal-sci-usi-amd64-..."
// for the clean version "2254.0.0"), so the filter judges a tag by its normalized
// form and by its major.minor.patch core. It errs on the side of fetching: a tag
// that is not strictly valid semver (the same test validateImageVersions applies
// to tags), or that a Shoot references, is always kept. A Shoot reference matches
// the normalized tag, its core, or any referenced version the tag extends
// (e.g. reference "2150.1.0-rc.1" and tag "2150.1.0-rc.1-baremetal-amd64").
// FilterByBlocklist still runs after the fetch and stays authoritative for every
// image that is pulled; the one divergence is a tag whose core differs from its
// "version" annotation, which is judged by the tag.
func (il *ImageLifecycle) TagFilter() TagFilter {
	return tagFilter{il: il}
}

type tagFilter struct{ il *ImageLifecycle }

func (f tagFilter) Keep(tag string) bool {
	rules := &f.il.rules
	if !rules.configured {
		return true
	}
	normalized := NormalizeTag(tag)
	parsed, err := semver.Parse(normalized)
	if err != nil {
		return true
	}
	core := fmt.Sprintf("%d.%d.%d", parsed.Major, parsed.Minor, parsed.Patch)

	if f.il.tagReferenced(normalized, core) {
		return true
	}
	if _, ok := rules.blocked[normalized]; ok {
		return false
	}
	if _, ok := rules.blocked[core]; ok {
		return false
	}
	return len(rules.patterns) == 0 || rules.patterns.matches(core)
}

// tagReferenced reports whether a Shoot references the tag, by its normalized
// form, its core version, or any referenced version the tag extends with a
// "-" or "+" suffix.
func (il *ImageLifecycle) tagReferenced(normalized, core string) bool {
	if il.versionReferenced(normalized) || il.versionReferenced(core) {
		return true
	}
	for ref := range il.Referenced {
		if rest, ok := strings.CutPrefix(normalized, ref); ok && rest != "" && (rest[0] == '-' || rest[0] == '+') {
			return true
		}
	}
	return false
}

// versionReferenced reports whether version is referenced by a Shoot.
func (il *ImageLifecycle) versionReferenced(version string) bool {
	_, ok := il.Referenced[version]
	return ok
}

// isReferenced reports whether the image's Version or CleanVersion is referenced
// by a Shoot.
func (il *ImageLifecycle) isReferenced(img SourceImage) bool {
	return il.versionReferenced(img.Version) || (img.CleanVersion != "" && il.versionReferenced(img.CleanVersion))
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

// versionPatterns is the compiled allowlist: a version is allowed when it
// satisfies at least one entry (OR).
type versionPatterns []versionPatternAll

// versionPatternAll is one allowlist entry: a version satisfies it only when it
// satisfies every term (AND). An entry written as a single pattern has one term.
type versionPatternAll []versionPattern

func (vps versionPatterns) matches(version string) bool {
	parsed, err := semver.ParseTolerant(version)
	if err != nil {
		return false
	}
	for _, all := range vps {
		if all.matches(parsed) {
			return true
		}
	}
	return false
}

func (all versionPatternAll) matches(v semver.Version) bool {
	for _, vp := range all {
		if !vp.matches(v) {
			return false
		}
	}
	return true
}

// parseVersionPatternAll parses one allowlist entry: one or more version
// patterns separated by whitespace, all of which must match (e.g.
// ">=2150.14.0 2150.*" means 2150.x from 2150.14.0 on). Every term is
// validated by parseVersionPattern, and the first malformed term is reported.
func parseVersionPatternAll(entry string) (versionPatternAll, error) {
	terms := strings.Fields(entry)
	if len(terms) == 0 {
		return nil, errors.New("pattern is empty")
	}
	all := make(versionPatternAll, 0, len(terms))
	for _, term := range terms {
		vp, err := parseVersionPattern(term)
		if err != nil {
			return nil, fmt.Errorf("term %q: %w", term, err)
		}
		all = append(all, vp)
	}
	return all, nil
}

// patternOp is how a versionPattern compares a version against its components.
type patternOp int

const (
	// opMatch is a glob match: every component is a fixed value or a wildcard.
	opMatch patternOp = iota
	// opGreaterOrEqual admits versions at or above the pattern's version.
	opGreaterOrEqual
	// opLess admits versions strictly below the pattern's version.
	opLess
)

// versionPattern is a match over semantic version components.
//
// In the default opMatch form it is glob-style: each of major/minor/patch is
// either a fixed value or a wildcard, and trailing components omitted from the
// pattern are treated as wildcards, so "2150" and "2150.*" both mean
// "major == 2150, any minor, any patch".
//
// With a ">=" or "<" prefix it is a bound on a complete version: all three
// components are fixed, with no wildcards and no omitted components. ">=2150.14.0"
// is an inclusive lower bound and admits 2150.14.0 and everything above it;
// "<2200.0.0" is an exclusive upper bound and admits everything below 2200.0.0.
// Prerelease and build metadata are ignored when comparing, as for glob
// patterns. No other operator is supported.
type versionPattern struct {
	op                  patternOp
	major, minor, patch patternComponent
}

type patternComponent struct {
	wildcard bool
	value    int
}

// parseVersionPattern parses a pattern such as "2150.*", "2150.1.0" or
// ">=2150.14.0" into a versionPattern. Only "*" and non-negative integers are
// accepted per component; at most three components are allowed. A bound pattern
// (">=" or "<") must be a complete major.minor.patch version without wildcards.
func parseVersionPattern(pattern string) (versionPattern, error) {
	trimmed := strings.TrimSpace(pattern)
	if trimmed == "" {
		return versionPattern{}, errors.New("pattern is empty")
	}
	op := opMatch
	if rest, ok := strings.CutPrefix(trimmed, ">="); ok {
		op, trimmed = opGreaterOrEqual, rest
	} else if rest, ok := strings.CutPrefix(trimmed, "<"); ok && !strings.HasPrefix(rest, "=") {
		op, trimmed = opLess, rest
	} else if trimmed[0] == '>' || trimmed[0] == '<' || trimmed[0] == '=' {
		return versionPattern{}, errors.New(`unsupported operator: only ">=" and "<" are supported`)
	}
	parts := strings.Split(trimmed, ".")
	if len(parts) > 3 {
		return versionPattern{}, errors.New("pattern has more than three components")
	}
	if op != opMatch && len(parts) != 3 {
		return versionPattern{}, errors.New("bound pattern must be a complete major.minor.patch version")
	}
	// Default omitted trailing components to wildcards.
	vp := versionPattern{
		op:    op,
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
		if op != opMatch && comp.wildcard {
			return versionPattern{}, errors.New("bound pattern must not contain wildcards")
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
	if p.op == opMatch {
		return p.major.matches(v.Major) && p.minor.matches(v.Minor) && p.patch.matches(v.Patch)
	}
	// A bound pattern has no wildcards (enforced by parseVersionPattern), so
	// compare the core versions directly.
	bound := semver.Version{Major: uint64(p.major.value), Minor: uint64(p.minor.value), Patch: uint64(p.patch.value)} //nolint:gosec // values are validated to be non-negative in parsePatternComponent
	cmp := semver.Version{Major: v.Major, Minor: v.Minor, Patch: v.Patch}.Compare(bound)
	if p.op == opLess {
		return cmp < 0
	}
	return cmp >= 0
}

func (c patternComponent) matches(v uint64) bool {
	return c.wildcard || uint64(c.value) == v //nolint:gosec // value is validated to be non-negative in parsePatternComponent
}
