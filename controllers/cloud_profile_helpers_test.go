// SPDX-FileCopyrightText: 2025 SAP SE or an SAP affiliate company
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"errors"
	"strings"
	"testing"

	gardenerv1beta1 "github.com/gardener/gardener/pkg/apis/core/v1beta1"

	"github.com/cobaltcore-dev/cloud-profile-sync/api/v1alpha1"
)

func TestGardenerVersionFromShoots_Found(t *testing.T) {
	shoots := []gardenerv1beta1.Shoot{
		{
			Status: gardenerv1beta1.ShootStatus{
				Gardener: gardenerv1beta1.Gardener{Version: "v1.150.2"},
			},
		},
	}
	ver, err := gardenerVersionFromShoots(shoots)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if *ver != "v1.150.2" {
		t.Errorf("expected v1.150.2, got %q", *ver)
	}
}

func TestGardenerVersionFromShoots_MinVersion(t *testing.T) {
	shoots := []gardenerv1beta1.Shoot{
		{Status: gardenerv1beta1.ShootStatus{Gardener: gardenerv1beta1.Gardener{Version: "v1.151.0"}}},
		{Status: gardenerv1beta1.ShootStatus{Gardener: gardenerv1beta1.Gardener{Version: "v1.150.2"}}},
		{Status: gardenerv1beta1.ShootStatus{Gardener: gardenerv1beta1.Gardener{Version: "v1.152.0"}}},
	}
	ver, err := gardenerVersionFromShoots(shoots)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if *ver != "v1.150.2" {
		t.Errorf("expected v1.150.2 (minimum), got %q", *ver)
	}
}

func TestGardenerVersionFromShoots_SkipsEmptyVersions(t *testing.T) {
	shoots := []gardenerv1beta1.Shoot{
		{Status: gardenerv1beta1.ShootStatus{}},
		{Status: gardenerv1beta1.ShootStatus{Gardener: gardenerv1beta1.Gardener{Version: "v1.150.2"}}},
	}
	ver, err := gardenerVersionFromShoots(shoots)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if *ver != "v1.150.2" {
		t.Errorf("expected v1.150.2, got %q", *ver)
	}
}

func TestGardenerVersionFromShoots_NoShoots(t *testing.T) {
	_, err := gardenerVersionFromShoots(nil)
	if !errors.Is(err, ErrNoShoots) {
		t.Fatalf("expected ErrNoShoots, got %v", err)
	}
}

func TestGardenerVersionFromShoots_EmptyVersion(t *testing.T) {
	shoots := []gardenerv1beta1.Shoot{
		{Status: gardenerv1beta1.ShootStatus{}},
	}
	_, err := gardenerVersionFromShoots(shoots)
	if !errors.Is(err, ErrNoShoots) {
		t.Fatalf("expected ErrNoShoots, got %v", err)
	}
}

func TestEnrichersFor(t *testing.T) {
	oci := v1alpha1.MachineImageUpdateSource{OCI: &v1alpha1.OCI{Registry: "registry.example.com", Repository: "account/repo"}}
	keppelEntry := v1alpha1.EnrichmentConfig{Keppel: &v1alpha1.KeppelEnrichment{APIHost: "keppel.region.example.com", Repository: "account/repo"}}

	tests := []struct {
		name    string
		update  v1alpha1.MachineImageUpdate
		want    int
		wantErr string
	}{
		{"OCI source with a Keppel entry", v1alpha1.MachineImageUpdate{Source: oci, Enrichment: []v1alpha1.EnrichmentConfig{keppelEntry}}, 1, ""},
		{"OCI source with several entries", v1alpha1.MachineImageUpdate{Source: oci, Enrichment: []v1alpha1.EnrichmentConfig{keppelEntry, keppelEntry}}, 2, ""},
		{"Glance source needs none", v1alpha1.MachineImageUpdate{Source: v1alpha1.MachineImageUpdateSource{Glance: &v1alpha1.GlanceSource{}}}, 0, ""},
		{"OCI source without an entry", v1alpha1.MachineImageUpdate{Source: oci}, 0, "an OCI source needs at least one enrichment"},
		{"entry without a provider", v1alpha1.MachineImageUpdate{Source: oci, Enrichment: []v1alpha1.EnrichmentConfig{{}}}, 0, "enrichment 1: no provider is set"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := enrichersFor(tt.update)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("expected an error containing %q, got %v", tt.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(got) != tt.want {
				t.Errorf("expected %d enrichers, got %d", tt.want, len(got))
			}
		})
	}
}
