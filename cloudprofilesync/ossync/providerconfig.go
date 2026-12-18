// SPDX-FileCopyrightText: 2025 SAP SE or an SAP affiliate company
// SPDX-License-Identifier: Apache-2.0

package ossync

import (
	"encoding/json"
	"slices"

	"k8s.io/apimachinery/pkg/runtime"
)

// UpdateMachineImages decodes only the machineImages field of providerConfig into []T, passes it to
// update and writes the result back. All other top-level fields are kept verbatim, so fields unknown to
// the vendored provider API version are not dropped. machineImages itself is round-tripped through T,
// so fields inside it that T does not know are still lost.
func UpdateMachineImages[T any](providerConfig *runtime.RawExtension, update func([]T) []T) (*runtime.RawExtension, error) {
	var fields map[string]json.RawMessage
	var machineImages []T
	if providerConfig != nil {
		if err := json.Unmarshal(providerConfig.Raw, &fields); err != nil {
			return nil, err
		}
		if raw, ok := fields["machineImages"]; ok {
			if err := json.Unmarshal(raw, &machineImages); err != nil {
				return nil, err
			}
		}
	}
	if fields == nil {
		fields = map[string]json.RawMessage{}
	}

	rawMachineImages, err := json.Marshal(update(machineImages))
	if err != nil {
		return nil, err
	}
	fields["machineImages"] = rawMachineImages

	raw, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	return &runtime.RawExtension{Raw: raw}, nil
}

// FindOrAppend returns a pointer to the first element of items matching match. If none matches,
// newItem is appended first. The returned pointer is only valid until items is appended to again.
func FindOrAppend[T any](items []T, match func(T) bool, newItem T) (updated []T, item *T) {
	i := slices.IndexFunc(items, match)
	if i == -1 {
		items = append(items, newItem)
		i = len(items) - 1
	}
	return items, &items[i]
}
