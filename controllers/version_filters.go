// SPDX-FileCopyrightText: 2025 SAP SE or an SAP affiliate company
// SPDX-License-Identifier: Apache-2.0
package controllers

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/blang/semver/v4"

	"github.com/cobaltcore-dev/cloud-profile-sync/api/v1alpha1"
	"github.com/cobaltcore-dev/cloud-profile-sync/cloudprofilesync/ossync"
	"github.com/cobaltcore-dev/cloud-profile-sync/cloudprofilesync/ossync/gc"
)

// buildVersionFilters builds the pure, version-based filters (blocklist and
// allowlist) configured for a machine image update, in the order they should be
// applied. Garbage collection is built separately. A malformed allowlist pattern
// is returned as an error so the caller can fail the reconcile.
func buildVersionFilters(update v1alpha1.MachineImageUpdate) ([]ossync.VersionFilter, error) {
	if update.Filters == nil {
		return nil, nil
	}
	var filters []ossync.VersionFilter
	if blocklist := newBlocklistFilter(update.Filters.BlockedVersions); blocklist != nil {
		filters = append(filters, blocklist)
	}
	allowlist, err := newAllowlistFilter(update.Filters.AllowedVersionPatterns)
	if err != nil {
		return nil, err
	}
	if allowlist != nil {
		filters = append(filters, allowlist)
	}
	return filters, nil
}

// chainFilter applies a sequence of VersionFilters in order. It is itself a
// VersionFilter so it can be assigned to ImageUpdater.Filter. An empty or nil
// chain is an identity filter.
type chainFilter []ossync.VersionFilter

// Filter applies each filter in order, feeding the output of one into the next.
// It never mutates its input beyond what the wrapped filters do and preserves
// order.
func (c chainFilter) Filter(images []ossync.SourceImage) []ossync.SourceImage {
	for _, f := range c {
		if f == nil {
			continue
		}
		images = f.Filter(images)
	}
	return images
}

// blocklistFilter removes versions that appear in an explicit blocklist. It is
// pure, order-preserving, and matches against both the full registry tag
// (SourceImage.Version) and the semantic version (SourceImage.CleanVersion).
type blocklistFilter struct {
	// blocked holds the set of blocked versions in SourceImage.Version space
	// (normalized "_" -> "+"). Entries are matched against both Version and
	// CleanVersion.
	blocked map[string]struct{}
}

// newBlocklistFilter builds a blocklistFilter from the configured versions.
// Returns nil when the list is empty (no filtering).
func newBlocklistFilter(versions []string) *blocklistFilter {
	if len(versions) == 0 {
		return nil
	}
	blocked := make(map[string]struct{}, len(versions))
	for _, v := range versions {
		blocked[gc.NormalizeTag(v)] = struct{}{}
	}
	return &blocklistFilter{blocked: blocked}
}

// Filter returns the subset of images not present in the blocklist. It never
// mutates its input and preserves order.
func (f *blocklistFilter) Filter(images []ossync.SourceImage) []ossync.SourceImage {
	kept := make([]ossync.SourceImage, 0, len(images))
	for _, img := range images {
		if !f.isBlocked(img) {
			kept = append(kept, img)
		}
	}
	return kept
}

func (f *blocklistFilter) isBlocked(img ossync.SourceImage) bool {
	if _, ok := f.blocked[img.Version]; ok {
		return true
	}
	if img.CleanVersion != "" {
		if _, ok := f.blocked[img.CleanVersion]; ok {
			return true
		}
	}
	return false
}

// allowlistFilter keeps only versions matching at least one allowed pattern. It
// is pure and order-preserving. An empty pattern set is represented by a nil
// filter (no filtering), so a non-nil allowlistFilter always has patterns.
type allowlistFilter struct {
	patterns []versionPattern
}

// newAllowlistFilter parses the configured glob-style patterns into
// versionPatterns. Returns nil when the list is empty (allow all). A malformed
// pattern is a build-time error so the reconcile fails fast rather than
// silently admitting or dropping everything.
func newAllowlistFilter(patterns []string) (*allowlistFilter, error) {
	if len(patterns) == 0 {
		return nil, nil
	}
	parsed := make([]versionPattern, 0, len(patterns))
	for _, p := range patterns {
		vp, err := parseVersionPattern(p)
		if err != nil {
			return nil, fmt.Errorf("invalid allowed version pattern %q: %w", p, err)
		}
		parsed = append(parsed, vp)
	}
	return &allowlistFilter{patterns: parsed}, nil
}

// Filter returns the subset of images matching at least one allowed pattern. It
// never mutates its input and preserves order.
func (f *allowlistFilter) Filter(images []ossync.SourceImage) []ossync.SourceImage {
	kept := make([]ossync.SourceImage, 0, len(images))
	for _, img := range images {
		if f.isAllowed(img) {
			kept = append(kept, img)
		}
	}
	return kept
}

func (f *allowlistFilter) isAllowed(img ossync.SourceImage) bool {
	version := img.CleanVersion
	if version == "" {
		version = img.Version
	}
	parsed, err := semver.ParseTolerant(version)
	if err != nil {
		// A version we cannot parse cannot be matched against a semver pattern.
		// Treat it as not allowed so patterns act as a strict whitelist.
		return false
	}
	for _, p := range f.patterns {
		if p.matches(parsed) {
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
	value    uint64
}

// parseVersionPattern parses a pattern such as "2150.*" or "2150.1.0" into a
// versionPattern. Only "*" and non-negative integers are accepted per component;
// at most three components are allowed.
func parseVersionPattern(pattern string) (versionPattern, error) {
	trimmed := strings.TrimSpace(pattern)
	if trimmed == "" {
		return versionPattern{}, fmt.Errorf("pattern is empty")
	}
	parts := strings.Split(trimmed, ".")
	if len(parts) > 3 {
		return versionPattern{}, fmt.Errorf("pattern has more than three components")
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
	value, err := strconv.ParseUint(part, 10, 64)
	if err != nil {
		return patternComponent{}, fmt.Errorf("component %q is neither %q nor a non-negative integer", part, "*")
	}
	return patternComponent{value: value}, nil
}

func (p versionPattern) matches(v semver.Version) bool {
	return p.major.matches(v.Major) && p.minor.matches(v.Minor) && p.patch.matches(v.Patch)
}

func (c patternComponent) matches(v uint64) bool {
	return c.wildcard || c.value == v
}
