// SPDX-FileCopyrightText: 2025 SAP SE or an SAP affiliate company
// SPDX-License-Identifier: Apache-2.0

package ossync

import "context"

// Enricher fills in data a Source did not provide, such as the publish time. It
// only sets fields that are still unset and never adds or removes images.
type Enricher interface {
	Enrich(ctx context.Context, images []SourceImage) ([]SourceImage, error)
}
