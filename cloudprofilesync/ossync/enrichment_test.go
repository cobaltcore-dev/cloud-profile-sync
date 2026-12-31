// SPDX-FileCopyrightText: 2025 SAP SE or an SAP affiliate company
// SPDX-License-Identifier: Apache-2.0

package ossync_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/go-logr/logr/funcr"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/cobaltcore-dev/cloud-profile-sync/cloudprofilesync/ossync"
)

// undatedSource returns its images exactly as given, dated or not.
type undatedSource struct{ images []ossync.SourceImage }

func (s undatedSource) GetVersions(context.Context) ([]ossync.SourceImage, error) {
	return slices.Clone(s.images), nil
}

// stubEnricher dates the versions it knows and counts how often it is asked.
type stubEnricher struct {
	knows map[string]time.Time // version -> publish time
	err   error
	calls int
}

func (e *stubEnricher) Enrich(_ context.Context, images []ossync.SourceImage) ([]ossync.SourceImage, error) {
	e.calls++
	if e.err != nil {
		return nil, e.err
	}
	out := slices.Clone(images)
	for i := range out {
		if at, ok := e.knows[out[i].Version]; ok && out[i].PublishedAt.IsZero() {
			out[i].PublishedAt = at
		}
	}
	return out, nil
}

var _ = Describe("ImageUpdater enrichment", func() {
	first := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	second := first.Add(48 * time.Hour)
	image := func(version string) ossync.SourceImage {
		return ossync.SourceImage{Version: version, Architectures: []string{"amd64"}}
	}

	var logs strings.Builder
	newUpdater := func(images []ossync.SourceImage, enrichers ...ossync.Enricher) ossync.ImageUpdater {
		logs.Reset()
		return ossync.ImageUpdater{
			Log:       funcr.New(func(prefix, args string) { logs.WriteString(prefix + args + "\n") }, funcr.Options{}),
			Source:    undatedSource{images: images},
			Enrichers: enrichers,
			ImageName: "test",
		}
	}
	publishedAt := func(images []ossync.SourceImage) map[string]time.Time {
		out := map[string]time.Time{}
		for _, img := range images {
			out[img.Version] = img.PublishedAt
		}
		return out
	}

	It("dates the images the source left undated and keeps the dates it set", func(ctx SpecContext) {
		own := image("1.0.0")
		own.PublishedAt = second
		updater := newUpdater([]ossync.SourceImage{own, image("2.0.0")},
			&stubEnricher{knows: map[string]time.Time{"1.0.0": first, "2.0.0": first}})

		got, err := updater.Fetch(ctx)
		Expect(err).To(Succeed())
		Expect(publishedAt(got)).To(Equal(map[string]time.Time{"1.0.0": second, "2.0.0": first}))
	})

	It("lets the first enricher that knows an image decide and only asks later ones for the rest", func(ctx SpecContext) {
		a := &stubEnricher{knows: map[string]time.Time{"1.0.0": first}}
		b := &stubEnricher{knows: map[string]time.Time{"1.0.0": second, "2.0.0": second}}
		c := &stubEnricher{knows: map[string]time.Time{"2.0.0": first}}
		updater := newUpdater([]ossync.SourceImage{image("1.0.0"), image("2.0.0")}, a, b, c)

		got, err := updater.Fetch(ctx)
		Expect(err).To(Succeed())
		Expect(publishedAt(got)).To(Equal(map[string]time.Time{"1.0.0": first, "2.0.0": second}))
		Expect(c.calls).To(BeZero(), "everything was dated by then, so the last enricher is not asked")
		Expect(logs.String()).To(ContainSubstring(`"msg"="applied enrichment" "image"="test" "enrichment"=1 "of"=3 "undatedBefore"=2 "undatedAfter"=1`))
	})

	It("does not ask an enricher when the source dated every image", func(ctx SpecContext) {
		dated := image("1.0.0")
		dated.PublishedAt = first
		e := &stubEnricher{}
		updater := newUpdater([]ossync.SourceImage{dated}, e)

		_, err := updater.Fetch(ctx)
		Expect(err).To(Succeed())
		Expect(e.calls).To(BeZero())
	})

	It("fails when an enricher fails, without falling through to the next one", func(ctx SpecContext) {
		boom := errors.New("unreachable")
		next := &stubEnricher{knows: map[string]time.Time{"1.0.0": first}}
		updater := newUpdater([]ossync.SourceImage{image("1.0.0")}, &stubEnricher{err: boom}, next)

		_, err := updater.Fetch(ctx)
		Expect(err).To(MatchError(ContainSubstring("enrichment 1 of 2")))
		Expect(err).To(MatchError(boom))
		Expect(next.calls).To(BeZero())
	})

	It("drops the images that stay undated, and says so", func(ctx SpecContext) {
		updater := newUpdater([]ossync.SourceImage{image("1.0.0"), image("2.0.0"), image("3.0.0")},
			&stubEnricher{knows: map[string]time.Time{"1.0.0": first, "3.0.0": first}})

		got, err := updater.Fetch(ctx)
		Expect(err).To(Succeed())
		Expect(publishedAt(got)).To(Equal(map[string]time.Time{"1.0.0": first, "3.0.0": first}))
		Expect(logs.String()).To(ContainSubstring(`"msg"="applied filter step" "step"="published-at" "before"=3 "after"=2 "removed"=1 "image"="test"`))
		Expect(logs.String()).To(ContainSubstring(`"msg"="skipping versions without a publish time" "image"="test" "count"=1 "versions"=["2.0.0"]`))
	})

	It("fails when no image can be dated, instead of returning nothing", func(ctx SpecContext) {
		updater := newUpdater([]ossync.SourceImage{image("1.0.0"), image("2.0.0")}, &stubEnricher{})

		got, err := updater.Fetch(ctx)
		Expect(err).To(MatchError(ContainSubstring("none of the 2 versions has a publish time")))
		Expect(got).To(BeNil())
	})

	It("drops undated images when there are no enrichers at all", func(ctx SpecContext) {
		dated := image("1.0.0")
		dated.PublishedAt = first
		updater := newUpdater([]ossync.SourceImage{dated, image("2.0.0")})

		got, err := updater.Fetch(ctx)
		Expect(err).To(Succeed())
		Expect(publishedAt(got)).To(Equal(map[string]time.Time{"1.0.0": first}))
	})

	It("lists at most ten of the undated versions", func(ctx SpecContext) {
		images := []ossync.SourceImage{}
		for _, v := range []string{"1.0.0", "1.0.1", "1.0.2", "1.0.3", "1.0.4", "1.0.5", "1.0.6", "1.0.7", "1.0.8", "1.0.9", "1.0.10", "1.0.11"} {
			images = append(images, image(v))
		}
		dated := image("2.0.0")
		dated.PublishedAt = first
		updater := newUpdater(append(images, dated))

		_, err := updater.Fetch(ctx)
		Expect(err).To(Succeed())
		Expect(logs.String()).To(ContainSubstring(`"count"=12`))
		Expect(logs.String()).To(ContainSubstring(`"1.0.9"`))
		Expect(logs.String()).NotTo(ContainSubstring(`"1.0.10"`))
	})
})
