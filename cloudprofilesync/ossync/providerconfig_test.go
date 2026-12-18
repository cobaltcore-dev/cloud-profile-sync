// SPDX-FileCopyrightText: 2025 SAP SE or an SAP affiliate company
// SPDX-License-Identifier: Apache-2.0

package ossync

import (
	"encoding/json"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
)

type testImage struct {
	Name     string   `json:"name"`
	Versions []string `json:"versions,omitempty"`
}

func appendImage(images []testImage) []testImage {
	return append(images, testImage{Name: "added"})
}

func TestUpdateMachineImages(t *testing.T) {
	tests := []struct {
		name    string
		in      *runtime.RawExtension
		want    map[string]string
		wantErr bool
	}{
		{
			name: "nil providerConfig",
			in:   nil,
			want: map[string]string{"machineImages": `[{"name":"added"}]`},
		},
		{
			name: "null providerConfig",
			in:   &runtime.RawExtension{Raw: []byte(`null`)},
			want: map[string]string{"machineImages": `[{"name":"added"}]`},
		},
		{
			name: "existing images are passed to update",
			in:   &runtime.RawExtension{Raw: []byte(`{"machineImages":[{"name":"existing","versions":["1.0.0"]}]}`)},
			want: map[string]string{"machineImages": `[{"name":"existing","versions":["1.0.0"]},{"name":"added"}]`},
		},
		{
			name: "other fields are preserved verbatim",
			in:   &runtime.RawExtension{Raw: []byte(`{"kind":"CloudProfileConfig","unknown":{"nested":[1,2,3]},"flag":false}`)},
			want: map[string]string{
				"kind":          `"CloudProfileConfig"`,
				"unknown":       `{"nested":[1,2,3]}`,
				"flag":          `false`,
				"machineImages": `[{"name":"added"}]`,
			},
		},
		{
			name:    "malformed providerConfig",
			in:      &runtime.RawExtension{Raw: []byte(`{not json`)},
			wantErr: true,
		},
		{
			name:    "malformed machineImages",
			in:      &runtime.RawExtension{Raw: []byte(`{"machineImages":{"name":"not-a-list"}}`)},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := UpdateMachineImages(tt.in, appendImage)
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected an error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("UpdateMachineImages: %v", err)
			}
			var got map[string]json.RawMessage
			if err := json.Unmarshal(out.Raw, &got); err != nil {
				t.Fatalf("unmarshal output: %v", err)
			}
			if len(got) != len(tt.want) {
				t.Errorf("got %d fields, want %d: %s", len(got), len(tt.want), out.Raw)
			}
			for k, want := range tt.want {
				if string(got[k]) != want {
					t.Errorf("field %q: got %s, want %s", k, got[k], want)
				}
			}
		})
	}
}

func TestFindOrAppend(t *testing.T) {
	byName := func(name string) func(testImage) bool {
		return func(i testImage) bool { return i.Name == name }
	}

	images := []testImage{{Name: "a"}, {Name: "b"}}

	images, b := FindOrAppend(images, byName("b"), testImage{Name: "b"})
	if len(images) != 2 {
		t.Fatalf("existing element: got %d elements, want 2", len(images))
	}
	b.Versions = append(b.Versions, "1.0.0")
	if len(images[1].Versions) != 1 {
		t.Error("pointer to existing element does not alias the slice element")
	}

	images, c := FindOrAppend(images, byName("c"), testImage{Name: "c"})
	if len(images) != 3 || images[2].Name != "c" {
		t.Fatalf("missing element: got %+v, want c appended", images)
	}
	c.Versions = append(c.Versions, "2.0.0")
	if len(images[2].Versions) != 1 {
		t.Error("pointer to appended element does not alias the slice element")
	}

	var empty []testImage
	empty, first := FindOrAppend(empty, byName("x"), testImage{Name: "x"})
	if len(empty) != 1 || first.Name != "x" {
		t.Errorf("nil slice: got %+v, want [x]", empty)
	}
}
