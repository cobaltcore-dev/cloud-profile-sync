// SPDX-FileCopyrightText: 2025 SAP SE or an SAP affiliate company
// SPDX-License-Identifier: Apache-2.0
package openstack

import (
	"cmp"
	"slices"

	openstackv1alpha1 "github.com/gardener/gardener-extension-provider-openstack/pkg/apis/openstack/v1alpha1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/cobaltcore-dev/cloud-profile-sync/cloudprofilesync/ossync"
)

type OpenStackProvider struct {
	ImageName          string
	EnableCapabilities bool
}

func sortRegions(regions []openstackv1alpha1.RegionIDMapping) {
	slices.SortFunc(regions, func(a, b openstackv1alpha1.RegionIDMapping) int {
		if c := cmp.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
}

func upsertRegions(regions []openstackv1alpha1.RegionIDMapping, images []ossync.RegionImage) []openstackv1alpha1.RegionIDMapping {
	for _, r := range images {
		var region *openstackv1alpha1.RegionIDMapping
		regions, region = ossync.FindOrAppend(regions,
			func(m openstackv1alpha1.RegionIDMapping) bool { return m.Name == r.Region },
			openstackv1alpha1.RegionIDMapping{Name: r.Region},
		)
		region.ID = r.ID
	}
	sortRegions(regions)
	return regions
}

func (p *OpenStackProvider) Configure(providerConfig *runtime.RawExtension, versions []ossync.SourceImage) (*runtime.RawExtension, error) {
	return ossync.UpdateMachineImages(providerConfig, func(machineImages []openstackv1alpha1.MachineImages) []openstackv1alpha1.MachineImages {
		machineImages, image := ossync.FindOrAppend(machineImages,
			func(m openstackv1alpha1.MachineImages) bool { return m.Name == p.ImageName },
			openstackv1alpha1.MachineImages{Name: p.ImageName, Versions: []openstackv1alpha1.MachineImageVersion{}},
		)

		for _, src := range versions {
			var entry *openstackv1alpha1.MachineImageVersion
			image.Versions, entry = ossync.FindOrAppend(image.Versions,
				func(v openstackv1alpha1.MachineImageVersion) bool { return v.Version == src.Version },
				openstackv1alpha1.MachineImageVersion{Version: src.Version},
			)

			if p.EnableCapabilities && src.Capabilities != nil {
				// validator.admission-openstack.extensions.gardener.cloud forbids both
				// regions and capabilityFlavors on the same version entry.
				entry.Regions = nil

				var flavor *openstackv1alpha1.MachineImageFlavor
				entry.CapabilityFlavors, flavor = ossync.FindOrAppend(entry.CapabilityFlavors,
					func(f openstackv1alpha1.MachineImageFlavor) bool {
						return ossync.CapabilitiesEqual(f.Capabilities, src.Capabilities)
					},
					openstackv1alpha1.MachineImageFlavor{Capabilities: src.Capabilities},
				)
				flavor.Regions = upsertRegions(flavor.Regions, src.Regions)
			} else {
				entry.Regions = upsertRegions(entry.Regions, src.Regions)
			}
		}
		return machineImages
	})
}
