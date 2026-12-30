// SPDX-FileCopyrightText: 2025 SAP SE or an SAP affiliate company
// SPDX-License-Identifier: Apache-2.0

package ossync_test

import (
	"time"

	"github.com/go-logr/logr"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/cobaltcore-dev/cloud-profile-sync/api/v1alpha1"
	"github.com/cobaltcore-dev/cloud-profile-sync/cloudprofilesync/ossync"
)

var _ = Describe("ImageLifecycle.TagFilter", func() {
	const flavoredTag = "2254.0.0-baremetal-sci-usi-amd64"

	newFilter := func(cfg *v1alpha1.MachineImageConfig, referenced ...string) ossync.TagFilter {
		ref := make(map[string]struct{}, len(referenced))
		for _, r := range referenced {
			ref[r] = struct{}{}
		}
		lc, err := ossync.NewImageLifecycle(logr.Discard(), cfg, "test", ref, time.Time{})
		Expect(err).To(Succeed())
		return lc.TagFilter()
	}

	keptOf := func(f ossync.TagFilter, tags ...string) []string {
		kept := []string{}
		for _, tag := range tags {
			if f.Keep(tag) {
				kept = append(kept, tag)
			}
		}
		return kept
	}

	DescribeTable("keeps every tag when nothing is configured",
		func(cfg *v1alpha1.MachineImageConfig) {
			f := newFilter(cfg)
			Expect(keptOf(f, "1.0.0", flavoredTag, "not-a-version")).To(HaveLen(3))
		},
		Entry("nil config", nil),
		Entry("empty config", &v1alpha1.MachineImageConfig{}),
	)

	Describe("allowlist", func() {
		It("judges a flavored tag by its major.minor.patch core", func() {
			f := newFilter(&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{"2254.*"}})
			Expect(keptOf(f, flavoredTag, "2150.1.0-baremetal-sci-usi-amd64", "2150.1.0")).To(Equal([]string{flavoredTag}))
		})

		It("matches exact patterns against the core", func() {
			f := newFilter(&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{"2254.0.0"}})
			Expect(keptOf(f, flavoredTag, "2254.0.1-baremetal-sci-usi-amd64")).To(Equal([]string{flavoredTag}))
		})

		It("normalizes the helm underscore before parsing", func() {
			f := newFilter(&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{"1.*"}})
			Expect(keptOf(f, "1.0.1_abc", "2.0.1_abc")).To(Equal([]string{"1.0.1_abc"}))
		})
	})

	Describe("lower-bound allowlist", func() {
		It("skips tags below the bound and keeps flavored tags at or above it", func() {
			f := newFilter(&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{">=2150.14.0"}})
			Expect(keptOf(f,
				"2150.13.0-baremetal-sci-usi-amd64",
				"2150.14.0-baremetal-sci-usi-amd64",
				"2150.14.1-baremetal-sci-usi-amd64",
				flavoredTag,
			)).To(Equal([]string{"2150.14.0-baremetal-sci-usi-amd64", "2150.14.1-baremetal-sci-usi-amd64", flavoredTag}))
		})

		It("applies an upper bound and a range to flavored tags", func() {
			f := newFilter(&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{">=2150.14.0 <2200.0.0"}})
			Expect(keptOf(f,
				"2150.13.0-baremetal-sci-usi-amd64",
				"2150.14.0-baremetal-sci-usi-amd64",
				"2199.9.9-baremetal-sci-usi-amd64",
				"2200.0.0-baremetal-sci-usi-amd64",
				flavoredTag,
			)).To(Equal([]string{
				"2150.14.0-baremetal-sci-usi-amd64",
				"2199.9.9-baremetal-sci-usi-amd64",
			}))
		})

		It("still keeps an above-range tag that a Shoot references", func() {
			f := newFilter(&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{"<2200.0.0"}}, "2262.0.0")
			Expect(keptOf(f, "2262.0.0-baremetal-sci-usi-amd64", "2263.0.0-baremetal-sci-usi-amd64")).
				To(Equal([]string{"2262.0.0-baremetal-sci-usi-amd64"}))
		})

		It("applies every term of an entry and ORs entries", func() {
			f := newFilter(&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{">=2150.14.0 2150.*", "2262.*"}})
			Expect(keptOf(f,
				"2150.13.0-baremetal-sci-usi-amd64",
				"2150.14.0-baremetal-sci-usi-amd64",
				"2151.0.0-baremetal-sci-usi-amd64",
				"2262.0.0-baremetal-sci-usi-amd64",
			)).To(Equal([]string{
				"2150.14.0-baremetal-sci-usi-amd64",
				"2262.0.0-baremetal-sci-usi-amd64",
			}))
		})

		It("still keeps a below-bound tag that a Shoot references", func() {
			f := newFilter(&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{">=2150.14.0"}}, "2150.10.0")
			Expect(keptOf(f, "2150.10.0-baremetal-sci-usi-amd64", "2150.11.0-baremetal-sci-usi-amd64")).
				To(Equal([]string{"2150.10.0-baremetal-sci-usi-amd64"}))
		})
	})

	Describe("blocklist", func() {
		It("blocks a plain version across all flavored tags of that version", func() {
			f := newFilter(&v1alpha1.MachineImageConfig{BlockedVersions: []string{"2254.0.0"}})
			Expect(keptOf(f, flavoredTag, "2254.0.0", "2254.0.1-baremetal-sci-usi-amd64")).To(Equal([]string{"2254.0.1-baremetal-sci-usi-amd64"}))
		})

		It("blocks a full tag exactly, leaving sibling flavors", func() {
			f := newFilter(&v1alpha1.MachineImageConfig{BlockedVersions: []string{flavoredTag}})
			Expect(keptOf(f, flavoredTag, "2254.0.0-baremetal-sci-usi-arm64")).To(Equal([]string{"2254.0.0-baremetal-sci-usi-arm64"}))
		})

		It("matches a blocked build-metadata version against the underscore tag", func() {
			f := newFilter(&v1alpha1.MachineImageConfig{BlockedVersions: []string{"1.0.1+abc"}})
			Expect(keptOf(f, "1.0.1_abc", "1.0.1_def")).To(Equal([]string{"1.0.1_def"}))
		})
	})

	Describe("blocklist and allowlist combined", func() {
		It("excludes a tag that is blocked even though it is allowed", func() {
			f := newFilter(&v1alpha1.MachineImageConfig{
				BlockedVersions:        []string{"2150.9.0"},
				AllowedVersionPatterns: []string{"2150.*"},
			})
			Expect(keptOf(f, "2150.1.0", "2150.9.0", "2428.0.0")).To(Equal([]string{"2150.1.0"}))
		})
	})

	Describe("real registry tag shapes", func() {
		It("applies a lower bound across flavors, builds and dotted suffixes", func() {
			f := newFilter(&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{">=2150.0.0"}})
			Expect(keptOf(f,
				"1877.19.2",
				"1877.10.1-metal-sci-usi-amd64-1877-10-1-1ea13527",
				"1912.0.0-metal-sci-pxe-amd64-1912.0-7f26b568-amd64",
				"2023.0.0-metal-sci-pxe-amd64-2023.0.0-7282bb71-amd64",
				"2150.0.0-metal-sci-usi-amd64-2150-0-0-b13490c7",
				"2150.4.1-baremetal-sci-usidev-amd64-2150-4-1-cd114649",
				"2262.0.0-baremetal-scibase-usi-amd64-2262-0-0-26d398c2",
			)).To(Equal([]string{
				"2150.0.0-metal-sci-usi-amd64-2150-0-0-b13490c7",
				"2150.4.1-baremetal-sci-usidev-amd64-2150-4-1-cd114649",
				"2262.0.0-baremetal-scibase-usi-amd64-2262-0-0-26d398c2",
			}))
		})

		It("always fetches the four-component tags, leaving the call to the annotation", func() {
			f := newFilter(&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{">=2150.0.0"}})
			Expect(f.Keep("1877.9.2.0-metal-sci-pxe-amd64-1877-9-2-6bb2b442")).To(BeTrue())
		})

		It("blocks every flavor and build of a blocked version", func() {
			f := newFilter(&v1alpha1.MachineImageConfig{BlockedVersions: []string{"1877.8.0"}})
			Expect(keptOf(f,
				"1877.8.0-metal-scibase-usi-amd64-1877-8-215271d2",
				"1877.8.0-metal-sci-pxe-amd64-1877-8-3cfe3dff",
				"1877.8.0-metal-sci-usidev-amd64-1877-8-b23d127d",
				"1877.9.0-metal-sci-usi-amd64-1877-9-4535bb5b",
			)).To(Equal([]string{"1877.9.0-metal-sci-usi-amd64-1877-9-4535bb5b"}))
		})
	})

	Describe("conservative cases", func() {
		It("keeps date-like and other tags that strict semver rejects", func() {
			f := newFilter(&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{"2150.*"}})
			Expect(keptOf(f, "20240101", "1877.7", "v2428.0.0", "2428.0.0", "2150.1.0")).
				To(Equal([]string{"20240101", "1877.7", "v2428.0.0", "2150.1.0"}))
		})

		It("keeps a tag that extends a referenced prerelease version", func() {
			f := newFilter(&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{"2428.*"}}, "2150.1.0-rc.1")
			Expect(keptOf(f,
				"2150.1.0-rc.1-baremetal-sci-usi-amd64",
				"2150.1.0-rc.2-baremetal-sci-usi-amd64",
				"2150.1.0-baremetal-sci-usi-amd64",
			)).To(Equal([]string{"2150.1.0-rc.1-baremetal-sci-usi-amd64"}))
		})

		It("keeps tags that are not valid semver", func() {
			f := newFilter(&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{"2150.*"}})
			Expect(keptOf(f, "latest", "build-0849f313", "2150.1.0")).To(Equal([]string{"latest", "build-0849f313", "2150.1.0"}))
		})

		It("keeps an excluded tag whose full tag is referenced by a Shoot", func() {
			f := newFilter(&v1alpha1.MachineImageConfig{BlockedVersions: []string{"2254.0.0"}}, flavoredTag)
			Expect(keptOf(f, flavoredTag, "2254.0.0-baremetal-sci-usi-arm64")).To(Equal([]string{flavoredTag}))
		})

		It("keeps an excluded tag whose clean version is referenced by a Shoot", func() {
			f := newFilter(&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{"2428.*"}}, "2254.0.0")
			Expect(keptOf(f, flavoredTag, "2150.1.0-baremetal-sci-usi-amd64")).To(Equal([]string{flavoredTag}))
		})

		It("keeps an excluded tag referenced via its underscore-normalized form", func() {
			f := newFilter(&v1alpha1.MachineImageConfig{BlockedVersions: []string{"1.0.1+abc"}}, "1.0.1+abc")
			Expect(keptOf(f, "1.0.1_abc")).To(Equal([]string{"1.0.1_abc"}))
		})
	})
})
