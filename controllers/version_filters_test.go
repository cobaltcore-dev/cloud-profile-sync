// SPDX-FileCopyrightText: 2025 SAP SE or an SAP affiliate company
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"testing"

	"github.com/cobaltcore-dev/cloud-profile-sync/api/v1alpha1"
	"github.com/cobaltcore-dev/cloud-profile-sync/cloudprofilesync/ossync"
)

func TestBlocklistFilter(t *testing.T) {
	tests := []struct {
		name    string
		blocked []string
		images  []ossync.SourceImage
		want    []string
	}{
		{
			name:    "empty blocklist yields nil filter",
			blocked: nil,
			images:  []ossync.SourceImage{{Version: "1.0.0"}},
			want:    []string{"1.0.0"},
		},
		{
			name:    "blocks by full tag",
			blocked: []string{"2428.0.0"},
			images:  []ossync.SourceImage{{Version: "2428.0.0"}, {Version: "2150.10.0"}},
			want:    []string{"2150.10.0"},
		},
		{
			name:    "blocks by clean version",
			blocked: []string{"2428.0.0"},
			images: []ossync.SourceImage{
				{Version: "2428.0.0-amd64", CleanVersion: "2428.0.0"},
				{Version: "2150.10.0-amd64", CleanVersion: "2150.10.0"},
			},
			want: []string{"2150.10.0-amd64"},
		},
		{
			name:    "normalizes underscore to plus before matching",
			blocked: []string{"1.0.1_abc"},
			images:  []ossync.SourceImage{{Version: "1.0.1+abc"}, {Version: "1.0.2"}},
			want:    []string{"1.0.2"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newBlocklistFilter(tc.blocked)
			if f == nil {
				// Empty blocklist must not filter anything.
				assertVersions(t, tc.images, tc.want)
				return
			}
			assertVersions(t, f.Filter(tc.images), tc.want)
		})
	}
}

func TestBlocklistFilterNilOnEmpty(t *testing.T) {
	if newBlocklistFilter(nil) != nil {
		t.Fatal("expected nil filter for empty blocklist")
	}
	if newBlocklistFilter([]string{}) != nil {
		t.Fatal("expected nil filter for empty blocklist")
	}
}

func TestAllowlistFilter(t *testing.T) {
	tests := []struct {
		name     string
		patterns []string
		images   []ossync.SourceImage
		want     []string
	}{
		{
			name:     "major wildcard keeps matching, drops others",
			patterns: []string{"2150.*"},
			images: []ossync.SourceImage{
				{Version: "2150.10.0"},
				{Version: "2150.0.0"},
				{Version: "2428.0.0"},
			},
			want: []string{"2150.10.0", "2150.0.0"},
		},
		{
			name:     "trailing components default to wildcard",
			patterns: []string{"2150"},
			images:   []ossync.SourceImage{{Version: "2150.3.1"}, {Version: "2151.0.0"}},
			want:     []string{"2150.3.1"},
		},
		{
			name:     "exact pattern matches only that version",
			patterns: []string{"2150.1.0"},
			images:   []ossync.SourceImage{{Version: "2150.1.0"}, {Version: "2150.1.1"}},
			want:     []string{"2150.1.0"},
		},
		{
			name:     "minor wildcard with fixed major and patch",
			patterns: []string{"2150.*.0"},
			images: []ossync.SourceImage{
				{Version: "2150.1.0"},
				{Version: "2150.2.0"},
				{Version: "2150.1.5"},
			},
			want: []string{"2150.1.0", "2150.2.0"},
		},
		{
			name:     "multiple patterns are ORed",
			patterns: []string{"2150.*", "2262.*"},
			images: []ossync.SourceImage{
				{Version: "2150.1.0"},
				{Version: "2262.0.0"},
				{Version: "2428.0.0"},
			},
			want: []string{"2150.1.0", "2262.0.0"},
		},
		{
			name:     "matches against clean version",
			patterns: []string{"2150.*"},
			images: []ossync.SourceImage{
				{Version: "2150.10.0-amd64", CleanVersion: "2150.10.0"},
				{Version: "2428.0.0-amd64", CleanVersion: "2428.0.0"},
			},
			want: []string{"2150.10.0-amd64"},
		},
		{
			name:     "unparseable version is not allowed",
			patterns: []string{"2150.*"},
			images:   []ossync.SourceImage{{Version: "not-a-version"}, {Version: "2150.1.0"}},
			want:     []string{"2150.1.0"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f, err := newAllowlistFilter(tc.patterns)
			if err != nil {
				t.Fatalf("unexpected error building allowlist: %v", err)
			}
			if f == nil {
				t.Fatal("expected non-nil filter for non-empty patterns")
			}
			assertVersions(t, f.Filter(tc.images), tc.want)
		})
	}
}

func TestAllowlistFilterNilOnEmpty(t *testing.T) {
	f, err := newAllowlistFilter(nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if f != nil {
		t.Fatal("expected nil filter for empty patterns (allow all)")
	}
}

func TestAllowlistFilterRejectsMalformedPattern(t *testing.T) {
	malformed := []string{
		"2150.x",     // non-numeric, non-wildcard component
		"2150.1.0.0", // too many components
		"",           // empty pattern
		"2150.*.*.*", // too many components with wildcards
		"v2150.*",    // prefix not a number
	}
	for _, p := range malformed {
		t.Run(p, func(t *testing.T) {
			if _, err := newAllowlistFilter([]string{p}); err == nil {
				t.Fatalf("expected error for malformed pattern %q", p)
			}
		})
	}
}

func TestChainFilterOrderAndComposition(t *testing.T) {
	// blocklist drops 2150.9.0; allowlist keeps only 2150.*; GC is not involved.
	blocklist := newBlocklistFilter([]string{"2150.9.0"})
	allowlist, err := newAllowlistFilter([]string{"2150.*"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	chain := chainFilter{blocklist, allowlist}

	images := []ossync.SourceImage{
		{Version: "2150.1.0"},
		{Version: "2150.9.0"}, // blocked
		{Version: "2428.0.0"}, // not allowed
	}
	assertVersions(t, chain.Filter(images), []string{"2150.1.0"})
}

func TestChainFilterSkipsNilAndEmptyIsIdentity(t *testing.T) {
	images := []ossync.SourceImage{{Version: "1.0.0"}, {Version: "2.0.0"}}

	empty := chainFilter{}
	assertVersions(t, empty.Filter(images), []string{"1.0.0", "2.0.0"})

	withNil := chainFilter{nil, newBlocklistFilter([]string{"1.0.0"}), nil}
	assertVersions(t, withNil.Filter(images), []string{"2.0.0"})
}

func TestBuildVersionFilters(t *testing.T) {
	t.Run("nil filters config yields none", func(t *testing.T) {
		got, err := buildVersionFilters(v1alpha1.MachineImageUpdate{})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("expected no filters, got %d", len(got))
		}
	})

	t.Run("blocklist before allowlist", func(t *testing.T) {
		got, err := buildVersionFilters(v1alpha1.MachineImageUpdate{
			Filters: &v1alpha1.MachineImageFilters{
				BlockedVersions:        []string{"2150.9.0"},
				AllowedVersionPatterns: []string{"2150.*"},
			},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 2 {
			t.Fatalf("expected 2 filters, got %d", len(got))
		}
		if _, ok := got[0].(*blocklistFilter); !ok {
			t.Fatalf("expected blocklist first, got %T", got[0])
		}
		if _, ok := got[1].(*allowlistFilter); !ok {
			t.Fatalf("expected allowlist second, got %T", got[1])
		}
	})

	t.Run("malformed allowlist pattern errors", func(t *testing.T) {
		_, err := buildVersionFilters(v1alpha1.MachineImageUpdate{
			Filters: &v1alpha1.MachineImageFilters{
				AllowedVersionPatterns: []string{"bad.pattern.x"},
			},
		})
		if err == nil {
			t.Fatal("expected error for malformed allowlist pattern")
		}
	})
}

// assertVersions compares the Version field of the given images to want, in
// order.
func assertVersions(t *testing.T, images []ossync.SourceImage, want []string) {
	t.Helper()
	got := versions(images)
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}
