// SPDX-FileCopyrightText: 2025 SAP SE or an SAP affiliate company
// SPDX-License-Identifier: Apache-2.0

package ossync_test

import (
	"fmt"
	"strings"
	"time"

	gardenerv1beta1 "github.com/gardener/gardener/pkg/apis/core/v1beta1"
	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/cobaltcore-dev/cloud-profile-sync/api/v1alpha1"
	"github.com/cobaltcore-dev/cloud-profile-sync/cloudprofilesync/ossync"
)

var _ = Describe("ImageLifecycle.FilterByBlocklist", func() {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

	versionsOf := func(images []ossync.SourceImage) []string {
		out := make([]string, 0, len(images))
		for _, img := range images {
			out = append(out, img.Version)
		}
		return out
	}

	// newLifecycle returns a lifecycle plus a getter for everything it logged.
	newLifecycle := func(cfg *v1alpha1.MachineImageConfig, referenced ...string) (*ossync.ImageLifecycle, func() string) {
		var logs strings.Builder
		log := funcr.New(func(prefix, args string) { logs.WriteString(prefix + args + "\n") }, funcr.Options{})
		ref := make(map[string]struct{}, len(referenced))
		for _, r := range referenced {
			ref[r] = struct{}{}
		}
		lc, err := ossync.NewImageLifecycle(log, cfg, "test", ref, now)
		Expect(err).To(Succeed())
		return lc, logs.String
	}

	Describe("no-op cases", func() {
		images := []ossync.SourceImage{{Version: "1.0.0"}, {Version: "2.0.0"}}

		It("returns the input for a nil config", func() {
			lc, _ := newLifecycle(nil)
			Expect(versionsOf(lc.FilterByBlocklist(images))).To(Equal([]string{"1.0.0", "2.0.0"}))
		})

		It("returns the input for an empty config", func() {
			lc, _ := newLifecycle(&v1alpha1.MachineImageConfig{})
			Expect(versionsOf(lc.FilterByBlocklist(images))).To(Equal([]string{"1.0.0", "2.0.0"}))
		})

		It("works with a zero-value logger", func() {
			lc, err := ossync.NewImageLifecycle(logr.Logger{}, &v1alpha1.MachineImageConfig{BlockedVersions: []string{"1.0.0"}}, "test", nil, now)
			Expect(err).To(Succeed())
			Expect(versionsOf(lc.FilterByBlocklist(images))).To(Equal([]string{"2.0.0"}))
		})

		It("tolerates nil Referenced", func() {
			lc, err := ossync.NewImageLifecycle(logr.Discard(), &v1alpha1.MachineImageConfig{BlockedVersions: []string{"1.0.0"}}, "test", nil, now)
			Expect(err).To(Succeed())
			Expect(versionsOf(lc.FilterByBlocklist(images))).To(Equal([]string{"2.0.0"}))
		})
	})

	Describe("blocklist", func() {
		DescribeTable("drops unreferenced blocked versions",
			func(blocked []string, images []ossync.SourceImage, want []string) {
				lc, _ := newLifecycle(&v1alpha1.MachineImageConfig{BlockedVersions: blocked})
				Expect(versionsOf(lc.FilterByBlocklist(images))).To(Equal(want))
			},
			Entry("by full tag",
				[]string{"2428.0.0"},
				[]ossync.SourceImage{{Version: "2428.0.0"}, {Version: "2150.10.0"}},
				[]string{"2150.10.0"}),
			Entry("by clean version",
				[]string{"2428.0.0"},
				[]ossync.SourceImage{
					{Version: "2428.0.0-amd64", CleanVersion: "2428.0.0"},
					{Version: "2150.10.0-amd64", CleanVersion: "2150.10.0"},
				},
				[]string{"2150.10.0-amd64"}),
			Entry("normalizing underscore to plus",
				[]string{"1.0.1_abc"},
				[]ossync.SourceImage{{Version: "1.0.1+abc"}, {Version: "1.0.2"}},
				[]string{"1.0.2"}),
			Entry("preserving order",
				[]string{"2.0.0"},
				[]ossync.SourceImage{{Version: "3.0.0"}, {Version: "2.0.0"}, {Version: "1.0.0"}},
				[]string{"3.0.0", "1.0.0"}),
		)
	})

	Describe("allowlist", func() {
		DescribeTable("keeps only matching versions",
			func(patterns []string, images []ossync.SourceImage, want []string) {
				lc, _ := newLifecycle(&v1alpha1.MachineImageConfig{AllowedVersionPatterns: patterns})
				Expect(versionsOf(lc.FilterByBlocklist(images))).To(Equal(want))
			},
			Entry("major wildcard",
				[]string{"2150.*"},
				[]ossync.SourceImage{{Version: "2150.10.0"}, {Version: "2150.0.0"}, {Version: "2428.0.0"}},
				[]string{"2150.10.0", "2150.0.0"}),
			Entry("trailing components default to wildcard",
				[]string{"2150"},
				[]ossync.SourceImage{{Version: "2150.3.1"}, {Version: "2151.0.0"}},
				[]string{"2150.3.1"}),
			Entry("exact pattern",
				[]string{"2150.1.0"},
				[]ossync.SourceImage{{Version: "2150.1.0"}, {Version: "2150.1.1"}},
				[]string{"2150.1.0"}),
			Entry("minor wildcard with fixed patch",
				[]string{"2150.*.0"},
				[]ossync.SourceImage{{Version: "2150.1.0"}, {Version: "2150.2.0"}, {Version: "2150.1.5"}},
				[]string{"2150.1.0", "2150.2.0"}),
			Entry("multiple patterns are ORed",
				[]string{"2150.*", "2262.*"},
				[]ossync.SourceImage{{Version: "2150.1.0"}, {Version: "2262.0.0"}, {Version: "2428.0.0"}},
				[]string{"2150.1.0", "2262.0.0"}),
			Entry("matching against the clean version",
				[]string{"2150.*"},
				[]ossync.SourceImage{
					{Version: "2150.10.0-amd64", CleanVersion: "2150.10.0"},
					{Version: "2428.0.0-amd64", CleanVersion: "2428.0.0"},
				},
				[]string{"2150.10.0-amd64"}),
			Entry("lower bound includes the bound itself",
				[]string{">=2150.14.0"},
				[]ossync.SourceImage{{Version: "2150.13.9"}, {Version: "2150.14.0"}, {Version: "2150.15.0"}, {Version: "2428.0.0"}},
				[]string{"2150.14.0", "2150.15.0", "2428.0.0"}),
			Entry("lower bound compares major before minor and patch",
				[]string{">=2150.14.3"},
				[]ossync.SourceImage{{Version: "2149.99.99"}, {Version: "2150.14.2"}, {Version: "2150.14.3"}, {Version: "2150.15.0"}, {Version: "2151.0.0"}},
				[]string{"2150.14.3", "2150.15.0", "2151.0.0"}),
			Entry("lower bound at zero admits everything",
				[]string{">=0.0.0"},
				[]ossync.SourceImage{{Version: "0.0.0"}, {Version: "1.2.3"}},
				[]string{"0.0.0", "1.2.3"}),
			Entry("terms in one entry are ANDed: glob with lower bound",
				[]string{">=2150.14.0 2150.*"},
				[]ossync.SourceImage{{Version: "2150.13.9"}, {Version: "2150.14.0"}, {Version: "2150.19.0"}, {Version: "2151.0.0"}, {Version: "2262.0.0"}},
				[]string{"2150.14.0", "2150.19.0"}),
			Entry("ANDed entry and a second entry are ORed",
				[]string{">=2150.14.0 2150.*", "2262.*"},
				[]ossync.SourceImage{{Version: "2150.13.9"}, {Version: "2150.14.0"}, {Version: "2151.0.0"}, {Version: "2262.1.0"}},
				[]string{"2150.14.0", "2262.1.0"}),
			Entry("an entry with contradictory terms matches nothing",
				[]string{"2150.* 2262.*"},
				[]ossync.SourceImage{{Version: "2150.1.0"}, {Version: "2262.0.0"}},
				[]string{}),
			Entry("whitespace between terms is flexible and order does not matter",
				[]string{"  2150.*\t>=2150.14.0 "},
				[]ossync.SourceImage{{Version: "2150.13.0"}, {Version: "2150.14.0"}},
				[]string{"2150.14.0"}),
			Entry("three terms must all match",
				[]string{">=2150.14.0 2150.* *.19.*"},
				[]ossync.SourceImage{{Version: "2150.14.0"}, {Version: "2150.19.0"}, {Version: "2151.19.0"}},
				[]string{"2150.19.0"}),
			Entry("upper bound excludes the bound itself",
				[]string{"<2200.0.0"},
				[]ossync.SourceImage{{Version: "2199.99.99"}, {Version: "2200.0.0"}, {Version: "2200.0.1"}, {Version: "2262.0.0"}},
				[]string{"2199.99.99"}),
			Entry("upper bound compares major before minor and patch",
				[]string{"<2150.14.3"},
				[]ossync.SourceImage{{Version: "2149.99.99"}, {Version: "2150.14.2"}, {Version: "2150.14.3"}, {Version: "2150.15.0"}, {Version: "2151.0.0"}},
				[]string{"2149.99.99", "2150.14.2"}),
			Entry("lower and upper bound form a half-open range",
				[]string{">=2150.14.0 <2200.0.0"},
				[]ossync.SourceImage{{Version: "2150.13.9"}, {Version: "2150.14.0"}, {Version: "2199.9.9"}, {Version: "2200.0.0"}, {Version: "2262.0.0"}},
				[]string{"2150.14.0", "2199.9.9"}),
			Entry("range terms are order independent",
				[]string{"<2200.0.0 >=2150.14.0"},
				[]ossync.SourceImage{{Version: "2150.13.9"}, {Version: "2150.14.0"}, {Version: "2200.0.0"}},
				[]string{"2150.14.0"}),
			Entry("range combined with a glob",
				[]string{">=2150.14.0 <2200.0.0 2150.*"},
				[]ossync.SourceImage{{Version: "2150.13.0"}, {Version: "2150.14.0"}, {Version: "2151.0.0"}, {Version: "2199.0.0"}},
				[]string{"2150.14.0"}),
			Entry("an empty range matches nothing",
				[]string{">=2200.0.0 <2150.0.0"},
				[]ossync.SourceImage{{Version: "2100.0.0"}, {Version: "2300.0.0"}},
				[]string{}),
			Entry("a range and a second entry are ORed",
				[]string{">=2150.14.0 <2200.0.0", "2262.*"},
				[]ossync.SourceImage{{Version: "2150.13.0"}, {Version: "2150.14.0"}, {Version: "2200.0.0"}, {Version: "2262.0.0"}},
				[]string{"2150.14.0", "2262.0.0"}),
			Entry("upper bound at zero matches nothing",
				[]string{"<0.0.0"},
				[]ossync.SourceImage{{Version: "0.0.0"}, {Version: "1.0.0"}},
				[]string{}),
			Entry("upper bound ignores prerelease and uses the clean version",
				[]string{"<2150.15.0"},
				[]ossync.SourceImage{
					{Version: "2150.15.0-amd64", CleanVersion: "2150.15.0"},
					{Version: "2150.14.0-amd64", CleanVersion: "2150.14.0"},
				},
				[]string{"2150.14.0-amd64"}),
			Entry("lower-bound and glob patterns are ORed",
				[]string{">=2428.0.0", "2150.*"},
				[]ossync.SourceImage{{Version: "2150.1.0"}, {Version: "2262.0.0"}, {Version: "2428.0.0"}},
				[]string{"2150.1.0", "2428.0.0"}),
			Entry("lower bound ignores prerelease and uses the clean version",
				[]string{">=2150.15.0"},
				[]ossync.SourceImage{
					{Version: "2150.15.0-amd64", CleanVersion: "2150.15.0"},
					{Version: "2150.14.0-amd64", CleanVersion: "2150.14.0"},
				},
				[]string{"2150.15.0-amd64"}),
			Entry("unparsable versions are not allowed",
				[]string{"2150.*"},
				[]ossync.SourceImage{{Version: "not-a-version"}, {Version: "2150.1.0"}},
				[]string{"2150.1.0"}),
		)

		It("rejects malformed patterns at construction, naming the image and pattern", func() {
			bad := []string{"2150.x", "2150.1.0.0", "", "2150.*.*.*", "v2150.*", "-1.*", "+2150.*", "02150.*",
				">", ">=", "<", "<=", "<=2200.0.0", "<2200", "<2200.0", "<2200.*", "<2200.0.*", "<*.0.0", "<<2200.0.0", "<>2200.0.0", "<2200.0.0.0", "=2200.0.0", ">*", "   ", "2150.* >2150.14.0", ">=2150.14.0 2150.x", ">=2150.14.0 >=", ">*.1.0", ">2150.*.3", ">2150.1.0.0",
				">>=2150.14.0", ">2150.14.0", ">2150.14.*", ">=2150.14.*", ">2150.*.*", ">2150", ">2150.14", ">=2150", ">*.*.*", "> 2150.x", ">>2150", "=>2150", "<2150"}
			for _, pattern := range bad {
				lc, err := ossync.NewImageLifecycle(logr.Discard(),
					&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{"2150.*", pattern}}, "test", nil, now)
				Expect(err).To(MatchError(And(ContainSubstring(`machine image "test"`), ContainSubstring(fmt.Sprintf("%q", pattern)))), "pattern %q", pattern)
				Expect(lc).To(BeNil(), "pattern %q", pattern)
			}
		})

		It("reports every malformed pattern, not just the first", func() {
			_, err := ossync.NewImageLifecycle(logr.Discard(),
				&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{"2150.x", "2150.*", "<=1.0.0"}}, "test", nil, now)
			Expect(err).To(MatchError(And(ContainSubstring(`"2150.x"`), ContainSubstring(`"<=1.0.0"`))))
		})

		It("does not validate when no allowlist is configured", func() {
			lc, err := ossync.NewImageLifecycle(logr.Discard(), nil, "test", nil, now)
			Expect(err).To(Succeed())
			Expect(lc.FilterByBlocklist([]ossync.SourceImage{{Version: "1.0.0"}})).To(HaveLen(1))
		})
	})

	Describe("blocklist and allowlist combined", func() {
		It("applies both", func() {
			lc, _ := newLifecycle(&v1alpha1.MachineImageConfig{
				BlockedVersions:        []string{"2150.9.0"},
				AllowedVersionPatterns: []string{"2150.*"},
			})
			got := lc.FilterByBlocklist([]ossync.SourceImage{
				{Version: "2150.1.0"},
				{Version: "2150.9.0"}, // blocked
				{Version: "2428.0.0"}, // not allowed
			})
			Expect(versionsOf(got)).To(Equal([]string{"2150.1.0"}))
		})
	})

	Describe("versions referenced by a Shoot", func() {
		deprecated := gardenerv1beta1.ClassificationDeprecated
		supported := gardenerv1beta1.ClassificationSupported

		It("force-deprecates a blocked, referenced version and logs it", func() {
			lc, logs := newLifecycle(&v1alpha1.MachineImageConfig{BlockedVersions: []string{"2150.9.0"}}, "2150.9.0")
			got := lc.FilterByBlocklist([]ossync.SourceImage{
				{Version: "2150.9.0", Classification: &supported},
				{Version: "2150.1.0"},
			})
			Expect(versionsOf(got)).To(Equal([]string{"2150.9.0", "2150.1.0"}))
			Expect(got[0].Classification).To(HaveValue(Equal(deprecated)))
			Expect(got[0].ExpirationDate).NotTo(BeNil())
			Expect(got[0].ExpirationDate.Time).To(Equal(now))
			Expect(got[1].Classification).To(BeNil(), "untouched versions must not be modified")
			Expect(got[1].ExpirationDate).To(BeNil())
			Expect(got[0].ForceExpire).To(BeTrue())
			Expect(got[1].ForceExpire).To(BeFalse())
			Expect(logs()).To(ContainSubstring("force-deprecated"))
			Expect(logs()).To(ContainSubstring("2150.9.0"))
		})

		It("force-deprecates a referenced version rejected by the allowlist", func() {
			lc, _ := newLifecycle(&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{"2150.*"}}, "1877.0.0")
			got := lc.FilterByBlocklist([]ossync.SourceImage{{Version: "1877.0.0"}, {Version: "1800.0.0"}, {Version: "2150.1.0"}})
			Expect(versionsOf(got)).To(Equal([]string{"1877.0.0", "2150.1.0"}))
			Expect(got[0].Classification).To(HaveValue(Equal(deprecated)))
			Expect(got[0].ExpirationDate.Time).To(Equal(now))
		})

		It("matches the reference against the clean version", func() {
			lc, _ := newLifecycle(&v1alpha1.MachineImageConfig{BlockedVersions: []string{"2150.9.0"}}, "2150.9.0")
			got := lc.FilterByBlocklist([]ossync.SourceImage{{Version: "2150.9.0-amd64", CleanVersion: "2150.9.0"}})
			Expect(got).To(HaveLen(1))
			Expect(got[0].Classification).To(HaveValue(Equal(deprecated)))
		})

		It("does not deprecate allowed versions that are referenced", func() {
			lc, _ := newLifecycle(&v1alpha1.MachineImageConfig{BlockedVersions: []string{"2150.9.0"}}, "2150.1.0")
			got := lc.FilterByBlocklist([]ossync.SourceImage{{Version: "2150.1.0"}})
			Expect(got).To(HaveLen(1))
			Expect(got[0].Classification).To(BeNil())
		})

		It("does not mutate the input slice", func() {
			lc, _ := newLifecycle(&v1alpha1.MachineImageConfig{BlockedVersions: []string{"2150.9.0"}}, "2150.9.0")
			in := []ossync.SourceImage{{Version: "2150.9.0"}}
			lc.FilterByBlocklist(in)
			Expect(in[0].Classification).To(BeNil())
			Expect(in[0].ExpirationDate).To(BeNil())
		})
	})

	Describe("everything excluded", func() {
		It("returns an empty result and logs when all versions are excluded", func() {
			lc, logs := newLifecycle(&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{"9999.*"}})
			got := lc.FilterByBlocklist([]ossync.SourceImage{{Version: "1.0.0"}, {Version: "2.0.0"}})
			Expect(got).To(BeEmpty())
			Expect(logs()).To(ContainSubstring("all versions excluded"))
		})

		It("does not log for an empty source", func() {
			lc, logs := newLifecycle(&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{"9999.*"}})
			Expect(lc.FilterByBlocklist(nil)).To(BeEmpty())
			Expect(logs()).To(BeEmpty())
		})
	})
})
