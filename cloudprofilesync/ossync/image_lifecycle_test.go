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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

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
		It("marks a blocked, referenced version ForceExpire and logs it", func() {
			lc, logs := newLifecycle(&v1alpha1.MachineImageConfig{BlockedVersions: []string{"2150.9.0"}}, "2150.9.0")
			got := lc.FilterByBlocklist([]ossync.SourceImage{
				{Version: "2150.9.0"},
				{Version: "2150.1.0"},
			})
			Expect(versionsOf(got)).To(Equal([]string{"2150.9.0", "2150.1.0"}))
			Expect(got[0].Classification).To(BeNil(), "the lifecycle is decided by Classify")
			Expect(got[0].ExpirationDate).To(BeNil())
			Expect(got[1].Classification).To(BeNil(), "untouched versions must not be modified")
			Expect(got[1].ExpirationDate).To(BeNil())
			Expect(got[0].ForceExpire).To(BeTrue())
			Expect(got[1].ForceExpire).To(BeFalse())
			Expect(logs()).To(ContainSubstring("force-deprecated"))
			Expect(logs()).To(ContainSubstring("2150.9.0"))
		})

		It("marks a referenced version rejected by the allowlist ForceExpire", func() {
			lc, _ := newLifecycle(&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{"2150.*"}}, "1877.0.0")
			got := lc.FilterByBlocklist([]ossync.SourceImage{{Version: "1877.0.0"}, {Version: "1800.0.0"}, {Version: "2150.1.0"}})
			Expect(versionsOf(got)).To(Equal([]string{"1877.0.0", "2150.1.0"}))
			Expect(got[0].ForceExpire).To(BeTrue())
			Expect(got[1].ForceExpire).To(BeFalse())
		})

		It("matches the reference against the clean version", func() {
			lc, _ := newLifecycle(&v1alpha1.MachineImageConfig{BlockedVersions: []string{"2150.9.0"}}, "2150.9.0")
			got := lc.FilterByBlocklist([]ossync.SourceImage{{Version: "2150.9.0-amd64", CleanVersion: "2150.9.0"}})
			Expect(got).To(HaveLen(1))
			Expect(got[0].ForceExpire).To(BeTrue())
		})

		It("does not mark allowed versions that are referenced", func() {
			lc, _ := newLifecycle(&v1alpha1.MachineImageConfig{BlockedVersions: []string{"2150.9.0"}}, "2150.1.0")
			got := lc.FilterByBlocklist([]ossync.SourceImage{{Version: "2150.1.0"}})
			Expect(got).To(HaveLen(1))
			Expect(got[0].ForceExpire).To(BeFalse())
		})

		It("does not mutate the input slice", func() {
			lc, _ := newLifecycle(&v1alpha1.MachineImageConfig{BlockedVersions: []string{"2150.9.0"}}, "2150.9.0")
			in := []ossync.SourceImage{{Version: "2150.9.0"}}
			lc.FilterByBlocklist(in)
			Expect(in[0].ForceExpire).To(BeFalse())
		})
	})

	Describe("step summary", func() {
		It("logs how many versions the step removed and force-deprecated", func() {
			lc, logs := newLifecycle(&v1alpha1.MachineImageConfig{
				BlockedVersions:        []string{"1.0.0", "2.0.0"},
				AllowedVersionPatterns: []string{"*"},
			}, "2.0.0")
			got := lc.FilterByBlocklist([]ossync.SourceImage{{Version: "1.0.0"}, {Version: "2.0.0"}, {Version: "3.0.0"}, {Version: "4.0.0"}})
			Expect(versionsOf(got)).To(Equal([]string{"2.0.0", "3.0.0", "4.0.0"}))
			Expect(logs()).To(ContainSubstring(`"msg"="applied filter step" "step"="blocklist-allowlist" "before"=4 "after"=3 "removed"=1 "image"="test"`))
			Expect(logs()).To(ContainSubstring(`"image"="test" "blockedVersions"=2 "allowedVersionPatterns"=1 "forceDeprecated"=1`))
		})

		It("logs the step even when nothing was removed", func() {
			lc, logs := newLifecycle(&v1alpha1.MachineImageConfig{BlockedVersions: []string{"9.9.9"}})
			Expect(lc.FilterByBlocklist([]ossync.SourceImage{{Version: "1.0.0"}})).To(HaveLen(1))
			Expect(logs()).To(ContainSubstring(`"step"="blocklist-allowlist" "before"=1 "after"=1 "removed"=0`))
		})

		It("does not log a step when no blocklist or allowlist is configured", func() {
			lc, logs := newLifecycle(&v1alpha1.MachineImageConfig{})
			_ = lc.FilterByBlocklist([]ossync.SourceImage{{Version: "1.0.0"}})
			Expect(logs()).To(BeEmpty())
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
			Expect(logs()).NotTo(ContainSubstring("all versions excluded"))
		})
	})
})

var _ = Describe("ImageLifecycle.FilterByStabilization", func() {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	week := 7 * 24 * time.Hour

	publishedAgo := func(d time.Duration) time.Time {
		return now.Add(-d)
	}

	versionsOf := func(images []ossync.SourceImage) []string {
		out := make([]string, 0, len(images))
		for _, img := range images {
			out = append(out, img.Version)
		}
		return out
	}

	newLifecycle := func(cfg *v1alpha1.MachineImageConfig, referenced ...string) (*ossync.ImageLifecycle, func() string) {
		var logs strings.Builder
		log := funcr.New(func(prefix, args string) { logs.WriteString(prefix + args + "\n") }, funcr.Options{})
		ref := make(map[string]struct{}, len(referenced))
		for _, r := range referenced {
			ref[r] = struct{}{}
		}
		return &ossync.ImageLifecycle{Log: log, Config: cfg, ImageName: "test", Referenced: ref, Now: now}, logs.String
	}

	withPeriod := func(d time.Duration) *v1alpha1.MachineImageConfig {
		return &v1alpha1.MachineImageConfig{Classification: &v1alpha1.ClassificationConfig{
			StabilizationPeriod: &metav1.Duration{Duration: d},
		}}
	}

	Describe("no-op cases", func() {
		// Publish times must not matter when stabilization is off.
		images := []ossync.SourceImage{
			{Version: "1.0.0"},
			{Version: "2.0.0", PublishedAt: publishedAgo(time.Minute)},
		}
		want := []string{"1.0.0", "2.0.0"}

		It("passes everything through for a nil config", func() {
			lc, _ := newLifecycle(nil)
			Expect(versionsOf(lc.FilterByStabilization(images))).To(Equal(want))
		})

		It("passes everything through when classification is unset", func() {
			lc, _ := newLifecycle(&v1alpha1.MachineImageConfig{})
			Expect(versionsOf(lc.FilterByStabilization(images))).To(Equal(want))
		})

		It("passes everything through when the period is unset", func() {
			lc, _ := newLifecycle(&v1alpha1.MachineImageConfig{Classification: &v1alpha1.ClassificationConfig{}})
			Expect(versionsOf(lc.FilterByStabilization(images))).To(Equal(want))
		})

		It("passes everything through when the period is zero", func() {
			lc, logs := newLifecycle(withPeriod(0))
			Expect(versionsOf(lc.FilterByStabilization(images))).To(Equal(want))
			Expect(logs()).To(BeEmpty())
		})
	})

	Describe("with a period set", func() {
		It("withholds versions younger than the period and keeps older ones", func() {
			lc, logs := newLifecycle(withPeriod(week))
			out := lc.FilterByStabilization([]ossync.SourceImage{
				{Version: "1.0.0", PublishedAt: publishedAgo(30 * 24 * time.Hour)},
				{Version: "2.0.0", PublishedAt: publishedAgo(week + time.Second)},
				{Version: "3.0.0", PublishedAt: publishedAgo(week - time.Second)},
				{Version: "4.0.0", PublishedAt: publishedAgo(time.Hour)},
			})
			Expect(versionsOf(out)).To(Equal([]string{"1.0.0", "2.0.0"}))
			Expect(logs()).To(ContainSubstring(`"msg"="applied filter step" "step"="stabilization" "before"=4 "after"=2 "removed"=2 "image"="test"`))
			Expect(logs()).To(ContainSubstring(`"stabilizationPeriod"="168h0m0s" "keptBecauseReferenced"=0`))
		})

		It("logs the step even when nothing was withheld", func() {
			lc, logs := newLifecycle(withPeriod(week))
			Expect(lc.FilterByStabilization([]ossync.SourceImage{{Version: "1.0.0", PublishedAt: publishedAgo(30 * 24 * time.Hour)}})).To(HaveLen(1))
			Expect(logs()).To(ContainSubstring(`"step"="stabilization" "before"=1 "after"=1 "removed"=0`))
		})

		It("keeps a version published exactly one period ago", func() {
			lc, _ := newLifecycle(withPeriod(week))
			out := lc.FilterByStabilization([]ossync.SourceImage{{Version: "1.0.0", PublishedAt: publishedAgo(week)}})
			Expect(versionsOf(out)).To(Equal([]string{"1.0.0"}))
		})

		It("withholds a version published in the future", func() {
			lc, _ := newLifecycle(withPeriod(week))
			out := lc.FilterByStabilization([]ossync.SourceImage{{Version: "1.0.0", PublishedAt: publishedAgo(-time.Hour)}})
			Expect(out).To(BeEmpty())
		})

		It("withholds a version without a publish time instead of admitting it unaged", func() {
			// Fetch guarantees a publish time; this is the defensive fallback.
			lc, _ := newLifecycle(withPeriod(week))
			out := lc.FilterByStabilization([]ossync.SourceImage{
				{Version: "1.0.0"},
				{Version: "2.0.0", PublishedAt: publishedAgo(30 * 24 * time.Hour)},
			})
			Expect(versionsOf(out)).To(Equal([]string{"2.0.0"}))
		})

		It("keeps a young version that a Shoot references, by tag or clean version", func() {
			lc, logs := newLifecycle(withPeriod(week), "1.0.0", "2.0.0")
			out := lc.FilterByStabilization([]ossync.SourceImage{
				{Version: "1.0.0", PublishedAt: publishedAgo(time.Hour)},
				{Version: "tag-2", CleanVersion: "2.0.0", PublishedAt: publishedAgo(time.Hour)},
				{Version: "3.0.0", PublishedAt: publishedAgo(time.Hour)},
			})
			Expect(versionsOf(out)).To(Equal([]string{"1.0.0", "tag-2"}))
			Expect(logs()).To(ContainSubstring(`"before"=3 "after"=2 "removed"=1`))
			Expect(logs()).To(ContainSubstring(`"keptBecauseReferenced"=2`))
		})

		It("does not mutate its input", func() {
			lc, _ := newLifecycle(withPeriod(week))
			in := []ossync.SourceImage{
				{Version: "1.0.0", PublishedAt: publishedAgo(time.Hour)},
				{Version: "2.0.0", PublishedAt: publishedAgo(30 * 24 * time.Hour)},
			}
			_ = lc.FilterByStabilization(in)
			Expect(versionsOf(in)).To(Equal([]string{"1.0.0", "2.0.0"}))
		})

		It("handles empty input", func() {
			lc, logs := newLifecycle(withPeriod(week))
			Expect(lc.FilterByStabilization(nil)).To(BeEmpty())
			Expect(logs()).To(ContainSubstring(`"before"=0 "after"=0 "removed"=0`))
		})
	})
})

var _ = Describe("ImageLifecycle.Classify", func() {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	const (
		day         = 24 * time.Hour
		defaultMax  = 180 * day // 4320h
		customMax   = 90 * day
		stabilizing = 14 * day
	)
	deprecated := gardenerv1beta1.ClassificationDeprecated
	supported := gardenerv1beta1.ClassificationSupported

	// ago returns a publish time d before now.
	ago := func(d time.Duration) time.Time { return now.Add(-d) }

	// img is a dated source image whose version is also its clean version.
	img := func(version string, publishedAgo time.Duration) ossync.SourceImage {
		return ossync.SourceImage{Version: version, PublishedAt: ago(publishedAgo)}
	}

	newLifecycle := func(cfg *v1alpha1.ClassificationConfig, referenced ...string) *ossync.ImageLifecycle {
		ref := make(map[string]struct{}, len(referenced))
		for _, r := range referenced {
			ref[r] = struct{}{}
		}
		lc := &ossync.ImageLifecycle{ImageName: "test", Referenced: ref, Now: now}
		if cfg != nil {
			lc.Config = &v1alpha1.MachineImageConfig{Classification: cfg}
		}
		return lc
	}

	byVersion := func(images []ossync.SourceImage) map[string]ossync.SourceImage {
		out := make(map[string]ossync.SourceImage, len(images))
		for _, i := range images {
			out[i.Version] = i
		}
		return out
	}

	It("marks the newest minor of a major supported, with expiry = publishedAt + default 6 months", func() {
		got := newLifecycle(nil).Classify([]ossync.SourceImage{img("2150.1.0", 10*day)})
		Expect(got).To(HaveLen(1))
		Expect(got[0].Classification).To(HaveValue(Equal(supported)))
		Expect(got[0].ExpirationDate).NotTo(BeNil())
		Expect(got[0].ExpirationDate.Time).To(Equal(ago(10 * day).Add(defaultMax)))
	})

	It("deprecates every version older than the latest of a major, but keeps their expiry anchored to publishedAt", func() {
		got := byVersion(newLifecycle(nil).Classify([]ossync.SourceImage{
			img("2150.1.0", 60*day),
			img("2150.2.0", 30*day),
			img("2150.3.0", 5*day),
		}))
		Expect(got["2150.1.0"].Classification).To(HaveValue(Equal(deprecated)))
		Expect(got["2150.2.0"].Classification).To(HaveValue(Equal(deprecated)))
		Expect(got["2150.3.0"].Classification).To(HaveValue(Equal(supported)))
		Expect(got["2150.1.0"].ExpirationDate.Time).To(Equal(ago(60 * day).Add(defaultMax)))
		Expect(got["2150.2.0"].ExpirationDate.Time).To(Equal(ago(30 * day).Add(defaultMax)))
	})

	It("keeps only the latest patch of the highest minor active", func() {
		got := byVersion(newLifecycle(nil).Classify([]ossync.SourceImage{
			img("2150.2.0", 30*day), img("2150.2.1", 5*day), img("2150.1.0", 60*day),
		}))
		Expect(got["2150.2.1"].Classification).To(HaveValue(Equal(supported)))
		Expect(got["2150.2.0"].Classification).To(HaveValue(Equal(deprecated)), "an older patch is superseded")
		Expect(got["2150.1.0"].Classification).To(HaveValue(Equal(deprecated)))
	})

	It("picks the active minor per major independently", func() {
		got := byVersion(newLifecycle(nil).Classify([]ossync.SourceImage{
			img("1877.5.0", 90*day), img("1877.6.0", 80*day), img("2150.1.0", 20*day), img("2262.0.0", 3*day),
		}))
		Expect(got["1877.5.0"].Classification).To(HaveValue(Equal(deprecated)))
		Expect(got["1877.6.0"].Classification).To(HaveValue(Equal(supported)))
		Expect(got["2150.1.0"].Classification).To(HaveValue(Equal(supported)), "a lower major is not superseded by a higher one")
		Expect(got["2262.0.0"].Classification).To(HaveValue(Equal(supported)))
	})

	It("removes an expired version that no Shoot references", func() {
		got := byVersion(newLifecycle(nil).Classify([]ossync.SourceImage{
			img("2150.1.0", defaultMax+day), img("2150.2.0", 5*day),
		}))
		Expect(got).NotTo(HaveKey("2150.1.0"))
		Expect(got).To(HaveKey("2150.2.0"))
	})

	It("keeps an expired version a Shoot references as deprecated with the past expiry, never as expired", func() {
		got := byVersion(newLifecycle(nil, "2150.1.0").Classify([]ossync.SourceImage{
			img("2150.1.0", defaultMax+day), img("2150.2.0", 5*day),
		}))
		Expect(got).To(HaveKey("2150.1.0"))
		Expect(got["2150.1.0"].Classification).To(HaveValue(Equal(deprecated)))
		Expect(got["2150.1.0"].ExpirationDate.Time).To(Equal(ago(defaultMax + day).Add(defaultMax)))
		Expect(got["2150.1.0"].ExpirationDate.Time).To(BeTemporally("<", now))
		Expect(got["2150.1.0"].ForceExpire).To(BeTrue(), "an expired version a Shoot uses is force-expired")
		Expect(got["2150.2.0"].ForceExpire).To(BeFalse())
	})

	It("expires an expired newest minor that is the only version", func() {
		// Expired takes priority over the active/superseded split.
		got := newLifecycle(nil, "2150.1.0").Classify([]ossync.SourceImage{img("2150.1.0", defaultMax+day)})
		Expect(got).To(HaveLen(1))
		Expect(got[0].Classification).To(HaveValue(Equal(deprecated)))
		Expect(got[0].ExpirationDate.Time).To(BeTemporally("<", now))
	})

	It("expires a version exactly at its expiry time", func() {
		got := newLifecycle(nil).Classify([]ossync.SourceImage{img("2150.1.0", defaultMax)})
		Expect(got).To(BeEmpty())
	})

	It("honors a custom maxSupportedAge", func() {
		lc := newLifecycle(&v1alpha1.ClassificationConfig{MaxSupportedAge: &metav1.Duration{Duration: customMax}})
		got := byVersion(lc.Classify([]ossync.SourceImage{img("2150.1.0", customMax+day), img("2150.2.0", 10*day)}))
		Expect(got).NotTo(HaveKey("2150.1.0"))
		Expect(got["2150.2.0"].ExpirationDate.Time).To(Equal(ago(10 * day).Add(customMax)))
	})

	It("adds the stabilization period to the expiry", func() {
		lc := newLifecycle(&v1alpha1.ClassificationConfig{
			StabilizationPeriod: &metav1.Duration{Duration: stabilizing},
			MaxSupportedAge:     &metav1.Duration{Duration: customMax},
		})
		got := lc.Classify([]ossync.SourceImage{img("2150.1.0", 20*day)})
		Expect(got).To(HaveLen(1))
		Expect(got[0].ExpirationDate.Time).To(Equal(ago(20 * day).Add(stabilizing + customMax)))
	})

	It("falls back to the default for a non-positive maxSupportedAge", func() {
		lc := newLifecycle(&v1alpha1.ClassificationConfig{MaxSupportedAge: &metav1.Duration{}})
		got := lc.Classify([]ossync.SourceImage{img("2150.1.0", 10*day)})
		Expect(got[0].ExpirationDate.Time).To(Equal(ago(10 * day).Add(defaultMax)))
	})

	It("classifies the tags of one clean version together, anchored to the earliest publish time", func() {
		older := ossync.SourceImage{Version: "2150.1.0-amd64", CleanVersion: "2150.1.0", PublishedAt: ago(defaultMax + day)}
		newer := ossync.SourceImage{Version: "2150.1.0-arm64", CleanVersion: "2150.1.0", PublishedAt: ago(day)}
		Expect(newLifecycle(nil).Classify([]ossync.SourceImage{older, newer})).To(BeEmpty(),
			"the earliest flavor decides, so both tags are removed together")

		got := newLifecycle(nil, "2150.1.0").Classify([]ossync.SourceImage{older, newer})
		Expect(got).To(HaveLen(2))
		Expect(got[0].ExpirationDate).To(Equal(got[1].ExpirationDate))
		Expect(got[0].Classification).To(Equal(got[1].Classification))
	})

	It("deprecates ForceExpire images with an expiry of now and ignores them when choosing the active version", func() {
		blocked := img("2150.9.0", day)
		blocked.ForceExpire = true

		got := newLifecycle(nil).Classify([]ossync.SourceImage{blocked, img("2150.1.0", 20*day)})
		Expect(got).To(HaveLen(2))
		Expect(got[0].Classification).To(HaveValue(Equal(deprecated)))
		Expect(got[0].ExpirationDate.Time).To(Equal(now), "a blocked version is force-migrated now, not at its computed expiry")
		Expect(got[0].ForceExpire).To(BeTrue())
		Expect(blocked.Classification).To(BeNil(), "the input is not modified")
		Expect(got[1].Classification).To(HaveValue(Equal(supported)), "the blocked 2150.9 must not demote 2150.1")
	})

	It("never emits the expired classification", func() {
		images := []ossync.SourceImage{
			img("1877.0.0", 3*defaultMax), img("1877.1.0", defaultMax+day), img("2150.1.0", 30*day), img("2150.2.0", day),
		}
		for _, i := range newLifecycle(nil, "1877.0.0", "1877.1.0").Classify(images) {
			Expect(i.Classification).To(Or(HaveValue(Equal(supported)), HaveValue(Equal(deprecated))))
		}
	})

	It("is deterministic and does not modify its input", func() {
		input := []ossync.SourceImage{img("2150.1.0", 60*day), img("2150.2.0", 5*day)}
		lc := newLifecycle(nil)
		first := lc.Classify(input)
		Expect(lc.Classify(input)).To(Equal(first))
		Expect(input[0].Classification).To(BeNil())
		Expect(input[0].ExpirationDate).To(BeNil())
	})

	It("preserves the input order", func() {
		got := newLifecycle(nil).Classify([]ossync.SourceImage{img("2150.2.0", 5*day), img("1877.0.0", 20*day), img("2150.1.0", 60*day)})
		Expect([]string{got[0].Version, got[1].Version, got[2].Version}).To(Equal([]string{"2150.2.0", "1877.0.0", "2150.1.0"}))
	})

	It("does not classify or prune a version that has no publish time", func() {
		got := newLifecycle(nil).Classify([]ossync.SourceImage{{Version: "2150.1.0"}})
		Expect(got).To(HaveLen(1))
		Expect(got[0].Classification).To(HaveValue(Equal(supported)))
		Expect(got[0].ExpirationDate).To(BeNil())
	})

	It("logs a classification step", func() {
		var logs strings.Builder
		lc := newLifecycle(nil)
		lc.Log = funcr.New(func(prefix, args string) { logs.WriteString(prefix + args + "\n") }, funcr.Options{})
		lc.Classify([]ossync.SourceImage{img("2150.1.0", defaultMax+day), img("2150.2.0", 60*day), img("2150.3.0", day)})
		Expect(logs.String()).To(ContainSubstring(`"step"="classification"`))
		Expect(logs.String()).To(ContainSubstring(`"removed"=1`))
		Expect(logs.String()).To(ContainSubstring(`"deprecated"=1`))
	})
})
