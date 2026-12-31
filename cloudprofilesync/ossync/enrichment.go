// SPDX-FileCopyrightText: 2025 SAP SE or an SAP affiliate company
// SPDX-License-Identifier: Apache-2.0

package ossync

import (
	"context"
	"fmt"
)

// Enricher fills in data a Source did not provide, such as the publish time. It
// only sets fields that are still unset and never adds or removes images.
type Enricher interface {
	Enrich(ctx context.Context, images []SourceImage) ([]SourceImage, error)
}

const maxLoggedVersions = 10

func countUndated(images []SourceImage) int {
	n := 0
	for _, img := range images {
		if img.PublishedAt.IsZero() {
			n++
		}
	}
	return n
}

// enrich runs the enrichers in order while some image has no publish time: the
// first one that knows an image decides. An error from any of them fails the fetch.
func (iu *ImageUpdater) enrich(ctx context.Context, images []SourceImage) ([]SourceImage, error) {
	for i, enricher := range iu.Enrichers {
		before := countUndated(images)
		if before == 0 {
			break
		}
		enriched, err := enricher.Enrich(ctx, images)
		if err != nil {
			return nil, fmt.Errorf("enrichment %d of %d: %w", i+1, len(iu.Enrichers), err)
		}
		images = enriched
		iu.Log.Info("applied enrichment", "image", iu.ImageName, "enrichment", i+1, "of", len(iu.Enrichers),
			"undatedBefore", before, "undatedAfter", countUndated(images))
	}
	return images, nil
}

// dropUndated removes the images that still have no publish time. It is an error
// if none is left.
func (iu *ImageUpdater) dropUndated(images []SourceImage) ([]SourceImage, error) {
	dated := make([]SourceImage, 0, len(images))
	var undatedVersions []string
	for _, img := range images {
		if img.PublishedAt.IsZero() {
			undatedVersions = append(undatedVersions, img.Version)
		} else {
			dated = append(dated, img)
		}
	}
	LogFilterStep(iu.Log, "published-at", len(images), len(dated), "image", iu.ImageName)
	if len(undatedVersions) == 0 {
		return images, nil
	}

	iu.Log.Info("skipping versions without a publish time", "image", iu.ImageName,
		"count", len(undatedVersions), "versions", undatedVersions[:min(len(undatedVersions), maxLoggedVersions)])
	if len(dated) == 0 {
		return nil, fmt.Errorf("none of the %d versions has a publish time; check the source and its enrichment", len(images))
	}
	return dated, nil
}
