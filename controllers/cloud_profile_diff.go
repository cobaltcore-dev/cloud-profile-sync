// SPDX-FileCopyrightText: 2025 SAP SE or an SAP affiliate company
// SPDX-License-Identifier: Apache-2.0
package controllers

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	gardenerv1beta1 "github.com/gardener/gardener/pkg/apis/core/v1beta1"
	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// change is one difference between the CloudProfile before and after a
// reconcile: a log message and its key/value pairs.
type change struct {
	message string
	kv      []any
}

// logChanges writes every change at Info level and returns how many there were.
func logChanges(log logr.Logger, changes []change) int {
	for _, c := range changes {
		log.Info(c.message, c.kv...)
	}
	return len(changes)
}

// field is one compared property of a version, rendered for the log.
type field struct {
	name  string
	value string
}

// diffMachineImages returns what differs between the machine images of the
// CloudProfile before and after the reconcile: versions that were added, removed
// or changed (classification, expiration date, architectures, in-place updates,
// capability flavors, ...), and a changed update strategy. The result follows the
// order of after, then the removed versions in the order of before.
func diffMachineImages(before, after []gardenerv1beta1.MachineImage) []change {
	var changes []change
	beforeByName := make(map[string]gardenerv1beta1.MachineImage, len(before))
	for _, img := range before {
		beforeByName[img.Name] = img
	}

	for _, img := range after {
		old := beforeByName[img.Name]
		if old.Name != "" && updateStrategyOf(old) != updateStrategyOf(img) {
			changes = append(changes, change{"machine image updated", []any{
				"image", img.Name,
				"changes", []string{fmt.Sprintf("updateStrategy: %s -> %s", orNone(updateStrategyOf(old)), orNone(updateStrategyOf(img)))},
			}})
		}
		oldVersions := make(map[string]gardenerv1beta1.MachineImageVersion, len(old.Versions))
		for _, v := range old.Versions {
			oldVersions[v.Version] = v
		}
		for _, v := range img.Versions {
			prev, existed := oldVersions[v.Version]
			if !existed {
				changes = append(changes, change{"machine image version added", append([]any{"image", img.Name, "version", v.Version}, fieldsKV(machineImageFields(v))...)})
				continue
			}
			if diffs := diffFields(machineImageFields(prev), machineImageFields(v)); len(diffs) > 0 {
				changes = append(changes, change{"machine image version updated", []any{"image", img.Name, "version", v.Version, "changes", diffs}})
			} else if !equality.Semantic.DeepEqual(prev, v) {
				changes = append(changes, change{"machine image version updated", []any{"image", img.Name, "version", v.Version, "changes", []string{"other fields"}}})
			}
		}
	}

	afterByName := make(map[string]gardenerv1beta1.MachineImage, len(after))
	for _, img := range after {
		afterByName[img.Name] = img
	}
	for _, img := range before {
		kept := make(map[string]struct{}, len(afterByName[img.Name].Versions))
		for _, v := range afterByName[img.Name].Versions {
			kept[v.Version] = struct{}{}
		}
		for _, v := range img.Versions {
			if _, ok := kept[v.Version]; !ok {
				changes = append(changes, change{"machine image version removed", append([]any{"image", img.Name, "version", v.Version}, fieldsKV(machineImageFields(v))...)})
			}
		}
	}
	return changes
}

// diffKubernetesVersions returns the added, removed and changed Kubernetes
// versions of the CloudProfile, in the order of after, then the removed ones.
func diffKubernetesVersions(before, after []gardenerv1beta1.ExpirableVersion) []change {
	var changes []change
	oldByVersion := make(map[string]gardenerv1beta1.ExpirableVersion, len(before))
	for _, v := range before {
		oldByVersion[v.Version] = v
	}
	kept := make(map[string]struct{}, len(after))
	for _, v := range after {
		kept[v.Version] = struct{}{}
		prev, existed := oldByVersion[v.Version]
		switch {
		case !existed:
			changes = append(changes, change{"kubernetes version added", append([]any{"version", v.Version}, fieldsKV(expirableVersionFields(v))...)})
		default:
			if diffs := diffFields(expirableVersionFields(prev), expirableVersionFields(v)); len(diffs) > 0 {
				changes = append(changes, change{"kubernetes version updated", []any{"version", v.Version, "changes", diffs}})
			} else if !equality.Semantic.DeepEqual(prev, v) {
				changes = append(changes, change{"kubernetes version updated", []any{"version", v.Version, "changes", []string{"other fields"}}})
			}
		}
	}
	for _, v := range before {
		if _, ok := kept[v.Version]; !ok {
			changes = append(changes, change{"kubernetes version removed", append([]any{"version", v.Version}, fieldsKV(expirableVersionFields(v))...)})
		}
	}
	return changes
}

func expirableVersionFields(v gardenerv1beta1.ExpirableVersion) []field {
	classification := ""
	if v.Classification != nil { //nolint:staticcheck // legacy fields; Lifecycle needs the VersionClassificationLifecycle feature gate
		classification = string(*v.Classification) //nolint:staticcheck // legacy fields; Lifecycle needs the VersionClassificationLifecycle feature gate
	}
	return []field{
		{"classification", orNone(classification)},
		{"expirationDate", formatTime(v.ExpirationDate)}, //nolint:staticcheck // legacy fields; Lifecycle needs the VersionClassificationLifecycle feature gate
	}
}

func machineImageFields(v gardenerv1beta1.MachineImageVersion) []field {
	inPlace := "none"
	if v.InPlaceUpdates != nil {
		inPlace = fmt.Sprintf("supported=%t", v.InPlaceUpdates.Supported)
		if v.InPlaceUpdates.MinVersionForUpdate != nil {
			inPlace += ",minVersionForUpdate=" + *v.InPlaceUpdates.MinVersionForUpdate
		}
	}
	return append(expirableVersionFields(v.ExpirableVersion),
		field{"architectures", orNone(strings.Join(v.Architectures, ","))},
		field{"inPlaceUpdates", inPlace},
		field{"capabilityFlavors", flavorsString(v.CapabilityFlavors)},
	)
}

// flavorsString renders the flavors in a stable, compact form.
func flavorsString(flavors []gardenerv1beta1.MachineImageFlavor) string {
	if len(flavors) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(flavors))
	for _, f := range flavors {
		raw, err := json.Marshal(f.Capabilities) // map keys are sorted
		if err != nil {
			raw = []byte("?")
		}
		parts = append(parts, string(raw))
	}
	slices.Sort(parts)
	return strings.Join(parts, ";")
}

// diffFields lists "name: old -> new" for every field whose value differs.
func diffFields(before, after []field) []string {
	var diffs []string
	for i := range after {
		if i < len(before) && before[i].name == after[i].name && before[i].value != after[i].value {
			diffs = append(diffs, fmt.Sprintf("%s: %s -> %s", after[i].name, before[i].value, after[i].value))
		}
	}
	return diffs
}

func fieldsKV(fields []field) []any {
	kv := make([]any, 0, 2*len(fields))
	for _, f := range fields {
		kv = append(kv, f.name, f.value)
	}
	return kv
}

func updateStrategyOf(img gardenerv1beta1.MachineImage) string {
	if img.UpdateStrategy == nil {
		return ""
	}
	return string(*img.UpdateStrategy)
}

func formatTime(t *metav1.Time) string {
	if t == nil {
		return "none"
	}
	return t.UTC().Format(time.RFC3339)
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}
