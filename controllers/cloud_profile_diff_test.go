// SPDX-FileCopyrightText: 2025 SAP SE or an SAP affiliate company
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"fmt"
	"strings"
	"testing"
	"time"

	gardenerv1beta1 "github.com/gardener/gardener/pkg/apis/core/v1beta1"
	"github.com/go-logr/logr/funcr"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func miVersion(version string, classification gardenerv1beta1.VersionClassification, expires *metav1.Time) gardenerv1beta1.MachineImageVersion {
	v := gardenerv1beta1.MachineImageVersion{
		Version:       version,
		Architectures: []string{"amd64"},
	}
	if classification != "" {
		v.Classification = &classification //nolint:staticcheck // legacy fields; Lifecycle needs the VersionClassificationLifecycle feature gate
	}
	v.ExpirationDate = expires //nolint:staticcheck // legacy fields; Lifecycle needs the VersionClassificationLifecycle feature gate
	return v
}

// render flattens changes to "message key=value ..." lines for assertions.
func render(changes []change) []string {
	out := make([]string, 0, len(changes))
	for _, c := range changes {
		var b strings.Builder
		b.WriteString(c.message)
		for i := 0; i+1 < len(c.kv); i += 2 {
			fmt.Fprintf(&b, " %v=%v", c.kv[i], c.kv[i+1])
		}
		out = append(out, b.String())
	}
	return out
}

func TestDiffMachineImages(t *testing.T) {
	d1 := metav1.NewTime(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
	d2 := metav1.NewTime(time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC))

	image := func(name string, versions ...gardenerv1beta1.MachineImageVersion) gardenerv1beta1.MachineImage {
		return gardenerv1beta1.MachineImage{Name: name, Versions: versions}
	}

	tests := []struct {
		name          string
		before, after []gardenerv1beta1.MachineImage
		want          []string
	}{
		{
			name:   "nothing changed",
			before: []gardenerv1beta1.MachineImage{image("a", miVersion("1.0.0", gardenerv1beta1.ClassificationSupported, &d1))},
			after:  []gardenerv1beta1.MachineImage{image("a", miVersion("1.0.0", gardenerv1beta1.ClassificationSupported, &d1))},
			want:   []string{},
		},
		{
			name:  "first reconcile adds everything",
			after: []gardenerv1beta1.MachineImage{image("a", miVersion("1.0.0", gardenerv1beta1.ClassificationSupported, &d1))},
			want: []string{
				"machine image version added image=a version=1.0.0 classification=supported expirationDate=2027-01-01T00:00:00Z architectures=amd64 inPlaceUpdates=none capabilityFlavors=none",
			},
		},
		{
			name:   "version removed",
			before: []gardenerv1beta1.MachineImage{image("a", miVersion("1.0.0", "", nil), miVersion("2.0.0", "", nil))},
			after:  []gardenerv1beta1.MachineImage{image("a", miVersion("2.0.0", "", nil))},
			want: []string{
				"machine image version removed image=a version=1.0.0 classification=none expirationDate=none architectures=amd64 inPlaceUpdates=none capabilityFlavors=none",
			},
		},
		{
			name:   "classification and expiration date changed",
			before: []gardenerv1beta1.MachineImage{image("a", miVersion("1.0.0", gardenerv1beta1.ClassificationSupported, &d1))},
			after:  []gardenerv1beta1.MachineImage{image("a", miVersion("1.0.0", gardenerv1beta1.ClassificationDeprecated, &d2))},
			want: []string{
				"machine image version updated image=a version=1.0.0 changes=[classification: supported -> deprecated expirationDate: 2027-01-01T00:00:00Z -> 2027-02-01T00:00:00Z]",
			},
		},
		{
			name:   "in-place updates and capability flavors changed",
			before: []gardenerv1beta1.MachineImage{image("a", miVersion("1.0.0", "", nil))},
			after: func() []gardenerv1beta1.MachineImage {
				v := miVersion("1.0.0", "", nil)
				minVersion := "1.0.0"
				v.InPlaceUpdates = &gardenerv1beta1.InPlaceUpdates{Supported: true, MinVersionForUpdate: &minVersion}
				v.CapabilityFlavors = []gardenerv1beta1.MachineImageFlavor{{Capabilities: gardenerv1beta1.Capabilities{"usi": {"true"}}}}
				return []gardenerv1beta1.MachineImage{image("a", v)}
			}(),
			want: []string{
				`machine image version updated image=a version=1.0.0 changes=[inPlaceUpdates: none -> supported=true,minVersionForUpdate=1.0.0 capabilityFlavors: none -> {"usi":["true"]}]`,
			},
		},
		{
			name:   "update strategy changed",
			before: []gardenerv1beta1.MachineImage{image("a", miVersion("1.0.0", "", nil))},
			after: func() []gardenerv1beta1.MachineImage {
				m := image("a", miVersion("1.0.0", "", nil))
				s := gardenerv1beta1.UpdateStrategyMajor
				m.UpdateStrategy = &s
				return []gardenerv1beta1.MachineImage{m}
			}(),
			want: []string{"machine image updated image=a changes=[updateStrategy: none -> major]"},
		},
		{
			name:   "a field the diff does not render is still reported",
			before: []gardenerv1beta1.MachineImage{image("a", miVersion("1.0.0", "", nil))},
			after: func() []gardenerv1beta1.MachineImage {
				v := miVersion("1.0.0", "", nil)
				v.CRI = []gardenerv1beta1.CRI{{Name: "containerd"}}
				return []gardenerv1beta1.MachineImage{image("a", v)}
			}(),
			want: []string{"machine image version updated image=a version=1.0.0 changes=[other fields]"},
		},
		{
			name: "versions of different images are kept apart",
			before: []gardenerv1beta1.MachineImage{
				image("a", miVersion("1.0.0", "", nil)),
				image("b", miVersion("1.0.0", gardenerv1beta1.ClassificationSupported, nil)),
			},
			after: []gardenerv1beta1.MachineImage{
				image("a", miVersion("1.0.0", "", nil)),
				image("b", miVersion("1.0.0", gardenerv1beta1.ClassificationDeprecated, nil)),
			},
			want: []string{"machine image version updated image=b version=1.0.0 changes=[classification: supported -> deprecated]"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := render(diffMachineImages(tc.before, tc.after))
			if strings.Join(got, "\n") != strings.Join(tc.want, "\n") {
				t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
		})
	}
}

func TestDiffKubernetesVersions(t *testing.T) {
	d := metav1.NewTime(time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC))
	supported := gardenerv1beta1.ClassificationSupported
	deprecated := gardenerv1beta1.ClassificationDeprecated

	before := []gardenerv1beta1.ExpirableVersion{
		{Version: "1.31.4", Classification: &supported},
		{Version: "1.32.1", Classification: &supported},
		{Version: "1.33.0", Classification: &supported},
	}
	after := []gardenerv1beta1.ExpirableVersion{
		{Version: "1.32.1", Classification: &deprecated, ExpirationDate: &d},
		{Version: "1.33.0", Classification: &supported},
		{Version: "1.34.0", Classification: &supported},
	}
	want := []string{
		"kubernetes version updated version=1.32.1 changes=[classification: supported -> deprecated expirationDate: none -> 2027-03-01T00:00:00Z]",
		"kubernetes version added version=1.34.0 classification=supported expirationDate=none",
		"kubernetes version removed version=1.31.4 classification=supported expirationDate=none",
	}
	got := render(diffKubernetesVersions(before, after))
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if got := diffKubernetesVersions(after, after); len(got) != 0 {
		t.Errorf("identical versions must not produce changes, got %v", render(got))
	}
}

func TestLogChanges(t *testing.T) {
	var out strings.Builder
	log := funcr.New(func(prefix, args string) { out.WriteString(prefix + args + "\n") }, funcr.Options{})

	n := logChanges(log, []change{
		{"machine image version added", []any{"image", "a", "version", "1.0.0"}},
		{"kubernetes version removed", []any{"version", "1.31.4"}},
	})
	if n != 2 {
		t.Errorf("logChanges returned %d, want 2", n)
	}
	for _, want := range []string{`"msg"="machine image version added" "image"="a" "version"="1.0.0"`, `"msg"="kubernetes version removed" "version"="1.31.4"`} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("log %q does not contain %q", out.String(), want)
		}
	}
}
