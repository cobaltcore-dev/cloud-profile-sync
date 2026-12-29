// SPDX-FileCopyrightText: 2025 SAP SE or an SAP affiliate company
// SPDX-License-Identifier: Apache-2.0

package controllers_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	gardenerv1beta1 "github.com/gardener/gardener/pkg/apis/core/v1beta1"
	providercfg "github.com/ironcore-dev/gardener-extension-provider-ironcore-metal/pkg/apis/metal/v1alpha1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/types"

	"github.com/cobaltcore-dev/cloud-profile-sync/api/v1alpha1"
	"github.com/cobaltcore-dev/cloud-profile-sync/cloudprofilesync/ossync"
	"github.com/cobaltcore-dev/cloud-profile-sync/controllers"
)

// publishedAgo returns a time d in the past, for the push time of a tag.
func publishedAgo(d time.Duration) time.Time {
	return time.Now().Add(-d)
}

// --- shared test helpers ---

// validMachineImage returns a machine image that satisfies Gardener CloudProfile
// validation (CRI, architecture and update strategy set).
func validMachineImage(name string, versions ...string) gardenerv1beta1.MachineImage {
	mivs := make([]gardenerv1beta1.MachineImageVersion, 0, len(versions))
	for _, v := range versions {
		mivs = append(mivs, gardenerv1beta1.MachineImageVersion{
			Version:       v,
			CRI:           []gardenerv1beta1.CRI{{Name: "containerd"}},
			Architectures: []string{"amd64"},
		})
	}
	return gardenerv1beta1.MachineImage{
		Name:           name,
		Versions:       mivs,
		UpdateStrategy: new(gardenerv1beta1.UpdateStrategyMajor),
	}
}

// setGC assigns the given garbage collection config to the ManagedCloudProfile
// spec. Garbage collection is configured once per profile and applies to all
// machine image updates.
func setGC(mcp *v1alpha1.ManagedCloudProfile, cfg *v1alpha1.GarbageCollectionConfig) {
	mcp.Spec.GarbageCollection = cfg
}

// referencingShoot returns a Shoot whose single worker pool uses the given
// version of the named machine image from the named CloudProfile.
func referencingShoot(name, cloudProfile, imageName, version string) *gardenerv1beta1.Shoot {
	return &gardenerv1beta1.Shoot{
		Name:      name,
		Namespace: metav1.NamespaceDefault,
		Spec: gardenerv1beta1.ShootSpec{
			CloudProfile: &gardenerv1beta1.CloudProfileReference{Name: cloudProfile},
			Provider: gardenerv1beta1.Provider{
				Workers: []gardenerv1beta1.Worker{{
					Name: "worker1",
					Machine: gardenerv1beta1.Machine{
						Image: &gardenerv1beta1.ShootMachineImage{Name: imageName, Version: &version},
					},
				}},
			},
		},
	}
}

// ociUpdateWithConfig returns a MachineImageUpdate that reads the shared test
// registry (versions 1.0.0 and 1.0.1+abc) and applies the given config.
// keppelEnrichment dates images from the Keppel API the test registry serves on
// the same address (see newRegistryFront).
func keppelEnrichment(repository string) []v1alpha1.EnrichmentConfig {
	return []v1alpha1.EnrichmentConfig{{Keppel: &v1alpha1.KeppelEnrichment{APIHost: registryAddr, Repository: repository, Insecure: true}}}
}

func ociUpdateWithConfig(cfg *v1alpha1.MachineImageConfig) v1alpha1.MachineImageUpdate {
	return v1alpha1.MachineImageUpdate{
		ImageName:  "the-image",
		Enrichment: keppelEnrichment(orasRepoName("repo")),
		Source: v1alpha1.MachineImageUpdateSource{
			OCI: &v1alpha1.OCI{Registry: registryAddr, Repository: orasRepoName("repo"), Insecure: true},
		},
		Provider: v1alpha1.MachineImageUpdateProvider{
			IroncoreMetal: &v1alpha1.MachineImagesUpdateProviderIroncoreMetal{
				Registry: registryAddr, Repository: orasRepoName("repo"),
			},
		},
		Config: cfg,
	}
}

// legacyLifecycle returns the legacy classification and expiration date of a
// machine image version.
func legacyLifecycle(v gardenerv1beta1.MachineImageVersion) (*gardenerv1beta1.VersionClassification, *metav1.Time) {
	return v.Classification, v.ExpirationDate //nolint:staticcheck // legacy fields; Lifecycle needs the VersionClassificationLifecycle feature gate
}

// versionByName returns the named version of the "the-image" machine image,
// failing the spec if it is absent.
func versionByName(cp *gardenerv1beta1.CloudProfile, version string) gardenerv1beta1.MachineImageVersion {
	GinkgoHelper()
	for _, mi := range cp.Spec.MachineImages {
		if mi.Name != "the-image" {
			continue
		}
		for _, v := range mi.Versions {
			if v.Version == version {
				return v
			}
		}
	}
	Fail("version " + version + " of image the-image not found in CloudProfile")
	return gardenerv1beta1.MachineImageVersion{}
}

// expectReconcileStatus waits until the ManagedCloudProfile reaches the given
// reconcile status, surfacing its conditions on failure.
func expectReconcileStatus(ctx context.Context, mcp *v1alpha1.ManagedCloudProfile, status v1alpha1.ReconcileStatus) {
	GinkgoHelper()
	Eventually(func(g Gomega) v1alpha1.ReconcileStatus {
		g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(mcp), mcp)).To(Succeed())
		return mcp.Status.Status
	}).Should(Equal(status), func() string {
		return fmt.Sprintf("conditions: %+v", mcp.Status.Conditions)
	})
}

// expectAppliedCondition asserts the CloudProfileApplied condition has the given
// status. Extra matchers (e.g. on Reason/Message) may be appended.
func expectAppliedCondition(mcp *v1alpha1.ManagedCloudProfile, status metav1.ConditionStatus, extra ...types.GomegaMatcher) {
	GinkgoHelper()
	matchers := append([]types.GomegaMatcher{
		HaveField("Type", controllers.CloudProfileAppliedConditionType),
		HaveField("Status", status),
	}, extra...)
	Expect(mcp.Status.Conditions).To(ContainElement(SatisfyAll(matchers...)))
}

// getCloudProfile fetches the CloudProfile named after the MCP, waiting for it
// to exist, and returns it.
func getCloudProfile(ctx context.Context, name string) *gardenerv1beta1.CloudProfile {
	GinkgoHelper()
	cp := &gardenerv1beta1.CloudProfile{}
	Eventually(func() error {
		return k8sClient.Get(ctx, client.ObjectKey{Name: name}, cp)
	}).Should(Succeed())
	return cp
}

// versionsByMachineImage returns the version strings of the named machine image in
// the CloudProfile spec.
func versionsByMachineImage(cp *gardenerv1beta1.CloudProfile, imageName string) []string {
	var versions []string
	for _, mi := range cp.Spec.MachineImages {
		if mi.Name == imageName {
			for _, v := range mi.Versions {
				versions = append(versions, v.Version)
			}
		}
	}
	return versions
}

// baseCloudProfileSpec returns a minimal valid CloudProfileSpec with regions,
// machine types, Kubernetes versions, and optional machine images. Callers should
// override other fields as needed.
func baseCloudProfileSpec(machineImages ...gardenerv1beta1.MachineImage) v1alpha1.CloudProfileSpec {
	amd64 := "amd64"
	usable := true
	spec := v1alpha1.CloudProfileSpec{
		Regions: []gardenerv1beta1.Region{
			{
				Name: "foo",
			},
		},
		MachineTypes: []gardenerv1beta1.MachineType{
			{
				Name:         "baz",
				Architecture: &amd64,
				Usable:       &usable,
			},
		},
		MachineImages: machineImages,
		Kubernetes: gardenerv1beta1.KubernetesSettings{
			Versions: []gardenerv1beta1.ExpirableVersion{{Version: "1.30.0"}},
		},
	}
	return spec
}

var _ = Describe("The ManagedCloudProfile reconciler", func() {
	amd64 := "amd64"

	AfterEach(func(ctx SpecContext) {
		Eventually(func(g Gomega) {
			var mcpList v1alpha1.ManagedCloudProfileList
			err := k8sClient.List(ctx, &mcpList)
			g.Expect(err).To(Succeed())

			for _, mcp := range mcpList.Items {
				g.Expect(mcp.Status.Status).ToNot(Equal(v1alpha1.ReconcileStatus("InProgress")))
			}
		}).Should(Succeed())

		var mcpList v1alpha1.ManagedCloudProfileList
		err := k8sClient.List(ctx, &mcpList)
		Expect(err).To(Succeed())
		for _, mcp := range mcpList.Items {
			Expect(k8sClient.Delete(ctx, &mcp)).To(Succeed())
		}

		Eventually(func() int {
			var updated v1alpha1.ManagedCloudProfileList
			err := k8sClient.List(ctx, &updated)
			Expect(err).To(Succeed())
			return len(updated.Items)
		}).Should(Equal(0))

		var shootList gardenerv1beta1.ShootList
		err = k8sClient.List(ctx, &shootList)
		Expect(err).To(Succeed())
		for _, shoot := range shootList.Items {
			Expect(k8sClient.Delete(ctx, &shoot)).To(Succeed())
		}

		var cpList gardenerv1beta1.CloudProfileList
		err = k8sClient.List(ctx, &cpList)
		Expect(err).To(Succeed())
		for _, cp := range cpList.Items {
			Expect(k8sClient.Delete(ctx, &cp)).To(Succeed())
		}

		var secList corev1.SecretList
		err = k8sClient.List(ctx, &secList)
		Expect(err).To(Succeed())
		for _, sec := range secList.Items {
			if sec.Namespace == metav1.NamespaceDefault && sec.Name == "oci" {
				Expect(k8sClient.Delete(ctx, &sec)).To(Succeed())
			}
		}

		Eventually(func() int {
			total := 0

			var mcpList v1alpha1.ManagedCloudProfileList
			err := k8sClient.List(ctx, &mcpList)
			Expect(err).To(Succeed())
			total += len(mcpList.Items)

			var shootList gardenerv1beta1.ShootList
			err = k8sClient.List(ctx, &shootList)
			Expect(err).To(Succeed())
			total += len(shootList.Items)

			var cpList gardenerv1beta1.CloudProfileList
			err = k8sClient.List(ctx, &cpList)
			Expect(err).To(Succeed())
			total += len(cpList.Items)

			return total
		}).Should(Equal(0))
	})

	It("should copy the spec of a ManagedCloudProfile to the respective CloudProfile", func(ctx SpecContext) {
		var mcp v1alpha1.ManagedCloudProfile
		mcp.Name = "test-mcp"
		mcp.Spec.CloudProfile = baseCloudProfileSpec(validMachineImage("bar", "0.3.0"))
		Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())

		expectReconcileStatus(ctx, &mcp, v1alpha1.SucceededReconcileStatus)
		expectAppliedCondition(&mcp, metav1.ConditionTrue)

		cloudProfile := getCloudProfile(ctx, mcp.Name)
		Expect(cloudProfile.Spec).To(Equal(controllers.CloudProfileSpecToGardener(&mcp.Spec.CloudProfile)))

		Expect(k8sClient.Delete(ctx, &mcp)).To(Succeed())
		Expect(k8sClient.Delete(ctx, cloudProfile)).To(Succeed())
	})

	It("propagates controlPlane.allowZonePinning to the generated CloudProfile", func(ctx SpecContext) {
		var mcp v1alpha1.ManagedCloudProfile
		mcp.Name = "test-mcp-zonepinning"
		mcp.Spec.CloudProfile = baseCloudProfileSpec(validMachineImage("bar", "0.3.0"))
		mcp.Spec.CloudProfile.ControlPlane = &gardenerv1beta1.CloudProfileControlPlane{AllowZonePinning: true}
		Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())

		expectReconcileStatus(ctx, &mcp, v1alpha1.SucceededReconcileStatus)
		expectAppliedCondition(&mcp, metav1.ConditionTrue)

		cloudProfile := getCloudProfile(ctx, mcp.Name)
		Expect(cloudProfile.Spec.ControlPlane).NotTo(BeNil())
		Expect(cloudProfile.Spec.ControlPlane.AllowZonePinning).To(BeTrue())

		Expect(k8sClient.Delete(ctx, &mcp)).To(Succeed())
		Expect(k8sClient.Delete(ctx, cloudProfile)).To(Succeed())
	})

	It("reports failure given an invalid cloudprofile", func(ctx SpecContext) {
		var mcp v1alpha1.ManagedCloudProfile
		mcp.Name = "test-invalid"
		Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())

		expectReconcileStatus(ctx, &mcp, v1alpha1.FailedReconcileStatus)
		expectAppliedCondition(&mcp, metav1.ConditionFalse)

		Expect(k8sClient.Delete(ctx, &mcp)).To(Succeed())
	})

	It("invokes the image updater based on an image source", func(ctx SpecContext) {
		var mcp v1alpha1.ManagedCloudProfile
		mcp.Name = "test-oci"
		mcp.Spec.CloudProfile = baseCloudProfileSpec()
		mcp.Spec.MachineImageUpdates = []v1alpha1.MachineImageUpdate{
			{
				Enrichment: keppelEnrichment(orasRepoName("repo")),
				Source: v1alpha1.MachineImageUpdateSource{
					OCI: &v1alpha1.OCI{
						Registry:   registryAddr,
						Repository: orasRepoName("repo"),
						Insecure:   true,
					},
				},
				Provider: v1alpha1.MachineImageUpdateProvider{
					IroncoreMetal: &v1alpha1.MachineImagesUpdateProviderIroncoreMetal{
						Registry:   registryAddr,
						Repository: orasRepoName("repo"),
					},
				},
				ImageName: "the-image",
			},
		}
		Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())

		expectReconcileStatus(ctx, &mcp, v1alpha1.SucceededReconcileStatus)
		expectAppliedCondition(&mcp, metav1.ConditionTrue)

		cloudProfile := getCloudProfile(ctx, mcp.Name)
		Expect(cloudProfile.Spec.Regions).To(Equal(mcp.Spec.CloudProfile.Regions))
		Expect(cloudProfile.Spec.MachineTypes).To(Equal(mcp.Spec.CloudProfile.MachineTypes))
		mi := cloudProfile.Spec.MachineImages
		Expect(mi).To(HaveLen(1))
		Expect(mi[0].Name).To(Equal("the-image"))
		vers := mi[0].Versions
		Expect(versionsByMachineImage(cloudProfile, "the-image")).To(ConsistOf("1.0.0", "1.0.1+abc"))
		// 1.0.1+abc is the latest version, so it is supported; the older 1.0.0 is
		// deprecated. Each expires the default max supported age after it was published.
		wantExpiry := time.Now().Add(-defaultPushAge + v1alpha1.DefaultMaxSupportedAge)
		for _, v := range vers {
			Expect(v.Architectures).To(Equal([]string{"amd64"}))
			Expect(v.CRI).To(Equal([]gardenerv1beta1.CRI{{Name: "containerd"}}))
			classification, expiration := legacyLifecycle(v)
			want := gardenerv1beta1.ClassificationSupported
			if v.Version == "1.0.0" {
				want = gardenerv1beta1.ClassificationDeprecated
			}
			Expect(classification).To(HaveValue(Equal(want)), v.Version)
			Expect(expiration).NotTo(BeNil())
			Expect(expiration.Time).To(BeTemporally("~", wantExpiry, time.Minute))
		}

		Expect(k8sClient.Delete(ctx, &mcp)).To(Succeed())
		Expect(k8sClient.Delete(ctx, cloudProfile)).To(Succeed())
	})

	It("excludes blocked and non-allowlisted versions from the CloudProfile", func(ctx SpecContext) {
		var mcp v1alpha1.ManagedCloudProfile
		mcp.Name = "test-oci-filters"
		mcp.Spec.CloudProfile = baseCloudProfileSpec()
		mcp.Spec.MachineImageUpdates = []v1alpha1.MachineImageUpdate{
			{
				Enrichment: keppelEnrichment(orasRepoName("repo")),
				Source: v1alpha1.MachineImageUpdateSource{
					OCI: &v1alpha1.OCI{
						Registry:   registryAddr,
						Repository: orasRepoName("repo"),
						Insecure:   true,
					},
				},
				Provider: v1alpha1.MachineImageUpdateProvider{
					IroncoreMetal: &v1alpha1.MachineImagesUpdateProviderIroncoreMetal{
						Registry:   registryAddr,
						Repository: orasRepoName("repo"),
					},
				},
				ImageName: "the-image",
				// The source yields 1.0.0 and 1.0.1+abc. Allow only major 1 and
				// block 1.0.1 so exactly 1.0.0 survives.
				Config: &v1alpha1.MachineImageConfig{
					AllowedVersionPatterns: []string{"1.*"},
					BlockedVersions:        []string{"1.0.1+abc"},
				},
			},
		}
		Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())

		expectReconcileStatus(ctx, &mcp, v1alpha1.SucceededReconcileStatus)

		cloudProfile := getCloudProfile(ctx, mcp.Name)
		vers := versionsByMachineImage(cloudProfile, "the-image")
		Expect(vers).To(ConsistOf("1.0.0"))

		Expect(k8sClient.Delete(ctx, &mcp)).To(Succeed())
		Expect(k8sClient.Delete(ctx, cloudProfile)).To(Succeed())
	})

	It("keeps a blocked version that a Shoot still references, force-deprecated", func(ctx SpecContext) {
		var mcp v1alpha1.ManagedCloudProfile
		mcp.Name = "test-oci-blocked-referenced"
		mcp.Spec.CloudProfile = baseCloudProfileSpec()
		mcp.Spec.MachineImageUpdates = []v1alpha1.MachineImageUpdate{
			ociUpdateWithConfig(&v1alpha1.MachineImageConfig{BlockedVersions: []string{"1.0.1+abc"}}),
		}

		// The Shoot must exist before the first reconcile so the version is seen
		// as referenced. The suite's AfterEach removes all Shoots.
		shoot := referencingShoot("blocked-referenced-shoot", mcp.Name, "the-image", "1.0.1+abc")
		Expect(k8sClient.Create(ctx, shoot)).To(Succeed())

		Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())
		expectReconcileStatus(ctx, &mcp, v1alpha1.SucceededReconcileStatus)

		cloudProfile := getCloudProfile(ctx, mcp.Name)
		Expect(versionsByMachineImage(cloudProfile, "the-image")).To(ConsistOf("1.0.0", "1.0.1+abc"))

		classification, expiration := legacyLifecycle(versionByName(cloudProfile, "1.0.1+abc"))
		Expect(classification).To(HaveValue(Equal(gardenerv1beta1.ClassificationDeprecated)))
		Expect(expiration).NotTo(BeNil())
		Expect(expiration.Time).To(BeTemporally("~", time.Now(), time.Minute))

		// A version the blocklist does not touch is classified normally: with 1.0.1+abc
		// blocked it is the latest, so it is supported.
		classification, expiration = legacyLifecycle(versionByName(cloudProfile, "1.0.0"))
		Expect(classification).To(HaveValue(Equal(gardenerv1beta1.ClassificationSupported)))
		Expect(expiration).NotTo(BeNil())
		Expect(expiration.Time).To(BeTemporally(">", time.Now()))

		Expect(k8sClient.Delete(ctx, &mcp)).To(Succeed())
		Expect(k8sClient.Delete(ctx, cloudProfile)).To(Succeed())
	})

	It("pulls an already-set later expiration date forward when a Shoot-referenced version is blocked", func(ctx SpecContext) {
		const name = "test-oci-blocked-later-expiry"
		later := metav1.NewTime(time.Now().AddDate(1, 0, 0))
		deprecated := gardenerv1beta1.ClassificationDeprecated

		// A live CloudProfile whose version already carries a far-future
		// expiration date, e.g. stamped earlier by another source. The reconciler
		// never reads the live CloudProfile's dates, so it must not postpone the expiry.
		var existing gardenerv1beta1.CloudProfile
		existing.Name = name
		existing.Spec.Regions = []gardenerv1beta1.Region{{Name: "foo"}}
		existing.Spec.MachineTypes = []gardenerv1beta1.MachineType{{Name: "baz"}}
		existing.Spec.Kubernetes.Versions = []gardenerv1beta1.ExpirableVersion{{Version: "1.30.0"}}
		existing.Spec.MachineImages = []gardenerv1beta1.MachineImage{{
			Name: "the-image",
			Versions: []gardenerv1beta1.MachineImageVersion{{
				ExpirableVersion: gardenerv1beta1.ExpirableVersion{
					Version:        "1.0.1+abc",
					Classification: &deprecated, //nolint:staticcheck // legacy fields; Lifecycle needs the VersionClassificationLifecycle feature gate
					ExpirationDate: &later,      //nolint:staticcheck // legacy fields; Lifecycle needs the VersionClassificationLifecycle feature gate
				},
				Architectures: []string{"amd64"},
			}},
		}}
		Expect(k8sClient.Create(ctx, &existing)).To(Succeed())

		var mcp v1alpha1.ManagedCloudProfile
		mcp.Name = name
		mcp.Spec.CloudProfile = baseCloudProfileSpec()
		mcp.Spec.MachineImageUpdates = []v1alpha1.MachineImageUpdate{
			ociUpdateWithConfig(&v1alpha1.MachineImageConfig{BlockedVersions: []string{"1.0.1+abc"}}),
		}
		shoot := referencingShoot("blocked-later-expiry-shoot", name, "the-image", "1.0.1+abc")
		Expect(k8sClient.Create(ctx, shoot)).To(Succeed())
		Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())
		expectReconcileStatus(ctx, &mcp, v1alpha1.SucceededReconcileStatus)

		cloudProfile := getCloudProfile(ctx, name)
		classification, expiration := legacyLifecycle(versionByName(cloudProfile, "1.0.1+abc"))
		Expect(classification).To(HaveValue(Equal(gardenerv1beta1.ClassificationDeprecated)))
		Expect(expiration).NotTo(BeNil())
		Expect(expiration.Time).To(BeTemporally("~", time.Now(), time.Minute), "the later pre-existing date must not postpone the expiry")

		Expect(k8sClient.Delete(ctx, &mcp)).To(Succeed())
		Expect(k8sClient.Delete(ctx, cloudProfile)).To(Succeed())
	})

	It("keeps the first expiration date of a force-deprecated version on later reconciles", func(ctx SpecContext) {
		const name = "test-oci-blocked-stable-expiry"
		first := metav1.NewTime(time.Now().Add(-2 * time.Hour).Truncate(time.Second))
		deprecated := gardenerv1beta1.ClassificationDeprecated

		// A live CloudProfile as an earlier reconcile left it: the blocked version
		// was stamped two hours ago.
		var existing gardenerv1beta1.CloudProfile
		existing.Name = name
		existing.Spec.Regions = []gardenerv1beta1.Region{{Name: "foo"}}
		existing.Spec.MachineTypes = []gardenerv1beta1.MachineType{{Name: "baz"}}
		existing.Spec.Kubernetes.Versions = []gardenerv1beta1.ExpirableVersion{{Version: "1.30.0"}}
		existing.Spec.MachineImages = []gardenerv1beta1.MachineImage{{
			Name: "the-image",
			Versions: []gardenerv1beta1.MachineImageVersion{{
				ExpirableVersion: gardenerv1beta1.ExpirableVersion{
					Version:        "1.0.1+abc",
					Classification: &deprecated, //nolint:staticcheck // legacy fields; Lifecycle needs the VersionClassificationLifecycle feature gate
					ExpirationDate: &first,      //nolint:staticcheck // legacy fields; Lifecycle needs the VersionClassificationLifecycle feature gate
				},
				Architectures: []string{"amd64"},
			}},
		}}
		Expect(k8sClient.Create(ctx, &existing)).To(Succeed())

		var mcp v1alpha1.ManagedCloudProfile
		mcp.Name = name
		mcp.Spec.CloudProfile = baseCloudProfileSpec()
		mcp.Spec.MachineImageUpdates = []v1alpha1.MachineImageUpdate{
			ociUpdateWithConfig(&v1alpha1.MachineImageConfig{BlockedVersions: []string{"1.0.1+abc"}}),
		}
		Expect(k8sClient.Create(ctx, referencingShoot("blocked-stable-expiry-shoot", name, "the-image", "1.0.1+abc"))).To(Succeed())
		Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())
		expectReconcileStatus(ctx, &mcp, v1alpha1.SucceededReconcileStatus)

		reconciler := &controllers.Reconciler{Client: k8sClient}
		for range 2 {
			_, err := reconciler.Reconcile(ctx, ctrl.Request{Name: name})
			Expect(err).ToNot(HaveOccurred())
		}

		cloudProfile := getCloudProfile(ctx, name)
		classification, expiration := legacyLifecycle(versionByName(cloudProfile, "1.0.1+abc"))
		Expect(classification).To(HaveValue(Equal(gardenerv1beta1.ClassificationDeprecated)))
		Expect(expiration).NotTo(BeNil())
		Expect(expiration.Time).To(BeTemporally("==", first.Time), "the first stamp must not move to the time of a later reconcile")

		Expect(k8sClient.Delete(ctx, &mcp)).To(Succeed())
		Expect(k8sClient.Delete(ctx, cloudProfile)).To(Succeed())
	})

	It("keeps a non-allowlisted version that a Shoot still references, force-deprecated", func(ctx SpecContext) {
		var mcp v1alpha1.ManagedCloudProfile
		mcp.Name = "test-oci-allowlist-referenced"
		mcp.Spec.CloudProfile = baseCloudProfileSpec()
		// Nothing in the source matches 9999.*: the unreferenced 1.0.1+abc is
		// dropped, the Shoot-referenced 1.0.0 is kept but deprecated.
		mcp.Spec.MachineImageUpdates = []v1alpha1.MachineImageUpdate{
			ociUpdateWithConfig(&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{"9999.*"}}),
		}

		shoot := referencingShoot("allowlist-referenced-shoot", mcp.Name, "the-image", "1.0.0")
		Expect(k8sClient.Create(ctx, shoot)).To(Succeed())

		Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())
		expectReconcileStatus(ctx, &mcp, v1alpha1.SucceededReconcileStatus)

		cloudProfile := getCloudProfile(ctx, mcp.Name)
		Expect(versionsByMachineImage(cloudProfile, "the-image")).To(ConsistOf("1.0.0"))
		classification, expiration := legacyLifecycle(versionByName(cloudProfile, "1.0.0"))
		Expect(classification).To(HaveValue(Equal(gardenerv1beta1.ClassificationDeprecated)))
		Expect(expiration).NotTo(BeNil())

		Expect(k8sClient.Delete(ctx, &mcp)).To(Succeed())
		Expect(k8sClient.Delete(ctx, cloudProfile)).To(Succeed())
	})

	Describe("version classification", func() {
		// Every spec uses its own repository: the registry keeps pushed tags
		// between specs.
		const classifyRepo = "account/classify-repo"
		const stableRepo = "account/classify-stable-repo"
		const day = 24 * time.Hour
		maxAge := v1alpha1.DefaultMaxSupportedAge

		classifyUpdate := func(repository string) v1alpha1.MachineImageUpdate {
			return v1alpha1.MachineImageUpdate{
				ImageName:  "classify-image",
				Enrichment: keppelEnrichment(repository),
				Source: v1alpha1.MachineImageUpdateSource{
					OCI: &v1alpha1.OCI{Registry: registryAddr, Repository: repository, Insecure: true},
				},
				Provider: v1alpha1.MachineImageUpdateProvider{
					IroncoreMetal: &v1alpha1.MachineImagesUpdateProviderIroncoreMetal{Registry: registryAddr, Repository: repository},
				},
			}
		}
		classifiedVersion := func(cp *gardenerv1beta1.CloudProfile, version string) gardenerv1beta1.MachineImageVersion {
			GinkgoHelper()
			for _, mi := range cp.Spec.MachineImages {
				if mi.Name != "classify-image" {
					continue
				}
				for _, v := range mi.Versions {
					if v.Version == version {
						return v
					}
				}
			}
			Fail("version " + version + " not found in the CloudProfile")
			return gardenerv1beta1.MachineImageVersion{}
		}

		It("anchors expiry to the publish time, deprecates older versions and prunes expired versions", func(ctx SpecContext) {
			// 1.0.0 and 2.0.0 are past the max supported age; 1.1.0 is an older minor
			// of major 1; 1.2.0 is the newest minor of major 1.
			published := map[string]time.Time{
				"1.0.0": publishedAgo(maxAge + 30*day),
				"1.1.0": publishedAgo(100 * day),
				"1.2.0": publishedAgo(5 * day),
				"2.0.0": publishedAgo(maxAge + 30*day),
			}
			for tag, at := range published {
				pushImage(ctx, classifyRepo, tag, nil)
				keppelAPI.setPushed(classifyRepo, tag, at)
			}

			var mcp v1alpha1.ManagedCloudProfile
			mcp.Name = "classify-mcp"
			mcp.Spec.CloudProfile = baseCloudProfileSpec()
			mcp.Spec.MachineImageUpdates = []v1alpha1.MachineImageUpdate{classifyUpdate(classifyRepo)}
			Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())
			// 2.0.0 is expired but a Shoot still runs it.
			Expect(k8sClient.Create(ctx, referencingShoot("classify-shoot", mcp.Name, "classify-image", "2.0.0"))).To(Succeed())

			reconciler := &controllers.Reconciler{Client: k8sClient}
			_, err := reconciler.Reconcile(ctx, ctrl.Request{Name: mcp.Name})
			Expect(err).ToNot(HaveOccurred())

			cp := getCloudProfile(ctx, mcp.Name)
			Expect(versionsByMachineImage(cp, "classify-image")).To(ConsistOf("1.1.0", "1.2.0", "2.0.0"),
				"the expired, unreferenced 1.0.0 is pruned")

			classification, expiration := legacyLifecycle(classifiedVersion(cp, "1.2.0"))
			Expect(classification).To(HaveValue(Equal(gardenerv1beta1.ClassificationSupported)))
			Expect(expiration.Time).To(BeTemporally("~", published["1.2.0"].Add(maxAge), time.Minute))

			classification, expiration = legacyLifecycle(classifiedVersion(cp, "1.1.0"))
			Expect(classification).To(HaveValue(Equal(gardenerv1beta1.ClassificationDeprecated)))
			Expect(expiration.Time).To(BeTemporally("~", published["1.1.0"].Add(maxAge), time.Minute))
			Expect(expiration.Time).To(BeTemporally(">", time.Now()), "a deprecated version keeps its deprecation window")

			// Gardener rejects classification "expired" without the lifecycle feature
			// gate; an expired, referenced version is deprecated with a past date.
			classification, expiration = legacyLifecycle(classifiedVersion(cp, "2.0.0"))
			Expect(classification).To(HaveValue(Equal(gardenerv1beta1.ClassificationDeprecated)))
			Expect(expiration.Time).To(BeTemporally("~", published["2.0.0"].Add(maxAge), time.Minute))
			Expect(expiration.Time).To(BeTemporally("<", time.Now()))

			Expect(k8sClient.Delete(ctx, &mcp)).To(Succeed())
			Expect(k8sClient.Delete(ctx, cp)).To(Succeed())
		})

		It("does not move the expiration date of an expired version a Shoot uses later than the one in the CloudProfile", func(ctx SpecContext) {
			const repo = "account/classify-expired-repo"
			pushImage(ctx, repo, "1.0.0", nil)
			pushImage(ctx, repo, "2.0.0", nil)
			keppelAPI.setPushed(repo, "1.0.0", publishedAgo(maxAge+30*day))
			keppelAPI.setPushed(repo, "2.0.0", publishedAgo(day))

			// The live CloudProfile already holds an earlier date than publishedAt+maxAge.
			earlier := metav1.NewTime(time.Now().Add(-40 * day).Truncate(time.Second))
			deprecated := gardenerv1beta1.ClassificationDeprecated
			var existing gardenerv1beta1.CloudProfile
			existing.Name = "classify-expired-mcp"
			existing.Spec.Regions = []gardenerv1beta1.Region{{Name: "foo"}}
			existing.Spec.MachineTypes = []gardenerv1beta1.MachineType{{Name: "baz"}}
			existing.Spec.Kubernetes.Versions = []gardenerv1beta1.ExpirableVersion{{Version: "1.30.0"}}
			existing.Spec.MachineImages = []gardenerv1beta1.MachineImage{{
				Name: "classify-image",
				Versions: []gardenerv1beta1.MachineImageVersion{{
					ExpirableVersion: gardenerv1beta1.ExpirableVersion{
						Version:        "1.0.0",
						Classification: &deprecated, //nolint:staticcheck // legacy fields; Lifecycle needs the VersionClassificationLifecycle feature gate
						ExpirationDate: &earlier,    //nolint:staticcheck // legacy fields; Lifecycle needs the VersionClassificationLifecycle feature gate
					},
					Architectures: []string{"amd64"},
				}},
			}}
			Expect(k8sClient.Create(ctx, &existing)).To(Succeed())

			var mcp v1alpha1.ManagedCloudProfile
			mcp.Name = existing.Name
			mcp.Spec.CloudProfile = baseCloudProfileSpec()
			mcp.Spec.MachineImageUpdates = []v1alpha1.MachineImageUpdate{classifyUpdate(repo)}
			Expect(k8sClient.Create(ctx, referencingShoot("classify-expired-shoot", mcp.Name, "classify-image", "1.0.0"))).To(Succeed())
			Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())
			expectReconcileStatus(ctx, &mcp, v1alpha1.SucceededReconcileStatus)

			cp := getCloudProfile(ctx, mcp.Name)
			classification, expiration := legacyLifecycle(classifiedVersion(cp, "1.0.0"))
			Expect(classification).To(HaveValue(Equal(gardenerv1beta1.ClassificationDeprecated)))
			Expect(expiration.Time).To(BeTemporally("==", earlier.Time), "the earlier date in the CloudProfile wins over publishedAt+maxAge")

			Expect(k8sClient.Delete(ctx, &mcp)).To(Succeed())
			Expect(k8sClient.Delete(ctx, cp)).To(Succeed())
		})

		It("keeps the same expiration date on every reconcile and honors maxSupportedAge", func(ctx SpecContext) {
			pushImage(ctx, stableRepo, "1.0.0", nil)
			pushImage(ctx, stableRepo, "1.1.0", nil)
			keppelAPI.setPushed(stableRepo, "1.0.0", publishedAgo(40*day))
			keppelAPI.setPushed(stableRepo, "1.1.0", publishedAgo(10*day))

			update := classifyUpdate(stableRepo)
			update.Config = &v1alpha1.MachineImageConfig{Classification: &v1alpha1.ClassificationConfig{
				MaxSupportedAge: &metav1.Duration{Duration: 30 * day},
			}}
			var mcp v1alpha1.ManagedCloudProfile
			mcp.Name = "classify-stable-mcp"
			mcp.Spec.CloudProfile = baseCloudProfileSpec()
			mcp.Spec.MachineImageUpdates = []v1alpha1.MachineImageUpdate{update}
			Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())

			reconciler := &controllers.Reconciler{Client: k8sClient}
			_, err := reconciler.Reconcile(ctx, ctrl.Request{Name: mcp.Name})
			Expect(err).ToNot(HaveOccurred())
			cp := getCloudProfile(ctx, mcp.Name)
			Expect(versionsByMachineImage(cp, "classify-image")).To(ConsistOf("1.1.0"), "1.0.0 is past the 30d max age")
			_, first := legacyLifecycle(classifiedVersion(cp, "1.1.0"))
			Expect(first.Time).To(BeTemporally("~", publishedAgo(10*day).Add(30*day), time.Minute))

			_, err = reconciler.Reconcile(ctx, ctrl.Request{Name: mcp.Name})
			Expect(err).ToNot(HaveOccurred())
			_, second := legacyLifecycle(classifiedVersion(getCloudProfile(ctx, mcp.Name), "1.1.0"))
			Expect(second.Time).To(Equal(first.Time), "the expiration date must not move between reconciles")

			Expect(k8sClient.Delete(ctx, &mcp)).To(Succeed())
			Expect(k8sClient.Delete(ctx, cp)).To(Succeed())
		})

		It("rejects a non-positive maxSupportedAge at admission", func(ctx SpecContext) {
			update := classifyUpdate(classifyRepo)
			update.Config = &v1alpha1.MachineImageConfig{Classification: &v1alpha1.ClassificationConfig{
				MaxSupportedAge: &metav1.Duration{},
			}}
			var mcp v1alpha1.ManagedCloudProfile
			mcp.Name = "classify-invalid-mcp"
			mcp.Spec.CloudProfile = baseCloudProfileSpec()
			mcp.Spec.MachineImageUpdates = []v1alpha1.MachineImageUpdate{update}
			Expect(k8sClient.Create(ctx, &mcp)).To(MatchError(ContainSubstring("maxSupportedAge must be positive")))
		})
	})

	DescribeTable("rejects an invalid enrichment at admission",
		func(ctx SpecContext, mutate func(*v1alpha1.MachineImageUpdate), wantMsg string) {
			update := ociUpdateWithConfig(nil)
			mutate(&update)
			var mcp v1alpha1.ManagedCloudProfile
			mcp.Name = "test-invalid-enrichment"
			mcp.Spec.CloudProfile = baseCloudProfileSpec()
			mcp.Spec.MachineImageUpdates = []v1alpha1.MachineImageUpdate{update}

			err := k8sClient.Create(ctx, &mcp)
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected an Invalid error, got %v", err)
			Expect(err).To(MatchError(ContainSubstring(wantMsg)))
		},
		Entry("an entry without a provider", func(u *v1alpha1.MachineImageUpdate) {
			u.Enrichment = []v1alpha1.EnrichmentConfig{{}}
		}, "an enrichment needs a provider"),
		Entry("keppel without an apiHost", func(u *v1alpha1.MachineImageUpdate) {
			u.Enrichment = []v1alpha1.EnrichmentConfig{{Keppel: &v1alpha1.KeppelEnrichment{Repository: "account/repo"}}}
		}, "apiHost"),
		Entry("apiHost with a scheme", func(u *v1alpha1.MachineImageUpdate) {
			u.Enrichment = []v1alpha1.EnrichmentConfig{{Keppel: &v1alpha1.KeppelEnrichment{APIHost: "https://keppel.region.example.com", Repository: "account/repo"}}}
		}, "apiHost"),
		Entry("apiHost with a path", func(u *v1alpha1.MachineImageUpdate) {
			u.Enrichment = []v1alpha1.EnrichmentConfig{{Keppel: &v1alpha1.KeppelEnrichment{APIHost: "keppel.region.example.com/x", Repository: "account/repo"}}}
		}, "apiHost"),
		Entry("an OCI source without enrichment", func(u *v1alpha1.MachineImageUpdate) {
			u.Enrichment = nil
		}, "an OCI source needs at least one enrichment"),
		Entry("keppel without a repository", func(u *v1alpha1.MachineImageUpdate) {
			u.Enrichment = []v1alpha1.EnrichmentConfig{{Keppel: &v1alpha1.KeppelEnrichment{APIHost: "keppel.region.example.com"}}}
		}, "repository"),
		Entry("a repository without an account", func(u *v1alpha1.MachineImageUpdate) {
			u.Enrichment = []v1alpha1.EnrichmentConfig{{Keppel: &v1alpha1.KeppelEnrichment{APIHost: "keppel.region.example.com", Repository: "repo"}}}
		}, "repository"),
	)

	DescribeTable("reads push times from the Keppel API host the spec names",
		func(ctx SpecContext, repository string, viaOther bool) {
			pushImage(ctx, repository, "1.0.0", nil)

			// A second Keppel API on its own address, for the spec that names it.
			other := newTestKeppel()
			otherServer := httptest.NewServer(other)
			DeferCleanup(otherServer.Close)

			update := ociUpdateWithConfig(nil)
			update.Source.OCI.Repository = repository
			update.Enrichment = keppelEnrichment(repository)
			if viaOther {
				update.Enrichment[0].Keppel.APIHost = strings.TrimPrefix(otherServer.URL, "http://")
			}
			var mcp v1alpha1.ManagedCloudProfile
			mcp.Name = "test-" + strings.ReplaceAll(repository, "/", "-")
			mcp.Spec.CloudProfile = baseCloudProfileSpec()
			mcp.Spec.MachineImageUpdates = []v1alpha1.MachineImageUpdate{update}
			Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())

			// The suite's reconciler asks the API host for the repository's push times.
			asked, notAsked := keppelAPI, other
			if viaOther {
				asked, notAsked = other, keppelAPI
			}
			Eventually(func() bool { return asked.requested(repository) }).Should(BeTrue())
			Expect(notAsked.requested(repository)).To(BeFalse())
			expectReconcileStatus(ctx, &mcp, v1alpha1.SucceededReconcileStatus)
		},
		Entry("the registry's own", "account/published-registry-host", false),
		Entry("another host", "account/published-api-host", true),
	)

	Describe("with several enrichment entries", func() {
		const repository = "account/enrichment-chain"

		// createWithEnrichment creates a ManagedCloudProfile for the repository whose
		// enrichment lists the given Keppel API hosts in order, with a stabilization
		// period of a week.
		createWithEnrichment := func(ctx SpecContext, name string, apiHosts ...string) *v1alpha1.ManagedCloudProfile {
			update := ociUpdateWithConfig(&v1alpha1.MachineImageConfig{
				Classification: &v1alpha1.ClassificationConfig{
					StabilizationPeriod: &metav1.Duration{Duration: 168 * time.Hour},
				},
			})
			update.Source.OCI.Repository = repository
			update.Enrichment = nil
			for _, host := range apiHosts {
				update.Enrichment = append(update.Enrichment,
					v1alpha1.EnrichmentConfig{Keppel: &v1alpha1.KeppelEnrichment{APIHost: host, Repository: repository, Insecure: true}})
			}
			var mcp v1alpha1.ManagedCloudProfile
			mcp.Name = name
			mcp.Spec.CloudProfile = baseCloudProfileSpec()
			mcp.Spec.MachineImageUpdates = []v1alpha1.MachineImageUpdate{update}
			Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())
			return &mcp
		}

		It("lets the first entry that knows a tag decide, ahead of the registry", func(ctx SpecContext) {
			pushImage(ctx, repository, "1.0.0", nil)
			other := newTestKeppel()
			otherServer := httptest.NewServer(other)
			DeferCleanup(otherServer.Close)
			// The first entry says the tag is a month old; the registry's own Keppel
			// says it was pushed an hour ago and the version would be withheld.
			other.setPushed(repository, "1.0.0", time.Now().Add(-30*24*time.Hour))

			mcp := createWithEnrichment(ctx, "test-enrichment-first-wins", strings.TrimPrefix(otherServer.URL, "http://"), registryAddr)

			expectReconcileStatus(ctx, mcp, v1alpha1.SucceededReconcileStatus)
			Expect(versionsByMachineImage(getCloudProfile(ctx, mcp.Name), "the-image")).To(ConsistOf("1.0.0"))
		})

		It("dates a tag from a later entry when an earlier one has no time for it", func(ctx SpecContext) {
			pushImage(ctx, repository, "2.0.0", nil)
			other := newTestKeppel()
			otherServer := httptest.NewServer(other)
			DeferCleanup(otherServer.Close)
			// The first entry reports no push time for the tag. Without the second
			// the tag would be skipped and the reconcile would fail.
			other.setPushed(repository, "2.0.0", time.Time{})
			// A month old on the registry's Keppel: old enough to pass stabilization.
			keppelAPI.setPushed(repository, "2.0.0", time.Now().Add(-30*24*time.Hour))

			mcp := createWithEnrichment(ctx, "test-enrichment-fallthrough", strings.TrimPrefix(otherServer.URL, "http://"), registryAddr)

			expectReconcileStatus(ctx, mcp, v1alpha1.SucceededReconcileStatus)
			Expect(versionsByMachineImage(getCloudProfile(ctx, mcp.Name), "the-image")).To(ConsistOf("2.0.0"))
			Expect(other.requested(repository)).To(BeTrue())
			Expect(keppelAPI.requested(repository)).To(BeTrue())
		})

		It("fails the reconcile when an entry is unreachable instead of dating from the next", func(ctx SpecContext) {
			pushImage(ctx, repository, "3.0.0", nil)
			other := newTestKeppel()
			otherServer := httptest.NewServer(other)
			DeferCleanup(otherServer.Close)
			other.fail(repository)
			keppelAPI.setPushed(repository, "3.0.0", time.Now().Add(-30*24*time.Hour))

			mcp := createWithEnrichment(ctx, "test-enrichment-unreachable", strings.TrimPrefix(otherServer.URL, "http://"), registryAddr)

			expectReconcileStatus(ctx, mcp, v1alpha1.FailedReconcileStatus)
			expectAppliedCondition(mcp, metav1.ConditionFalse, HaveField("Message", ContainSubstring("enrichment 1 of 2")))
		})
	})

	It("reads every page of a Keppel listing that does not fit in one response", func(ctx SpecContext) {
		const repository = "account/many-tags"
		versions := []string{"1.0.0", "1.1.0", "1.2.0", "2.0.0", "2.1.0"}
		for _, v := range versions {
			pushImage(ctx, repository, v, nil)
		}
		// Keppel caps a page at 1000 manifests; make the fake do the same at 2, so
		// these five tags span three pages.
		keppelAPI.setMaxPage(2)

		update := ociUpdateWithConfig(nil)
		update.Source.OCI.Repository = repository
		update.Enrichment = keppelEnrichment(repository)
		var mcp v1alpha1.ManagedCloudProfile
		mcp.Name = "test-keppel-paging"
		mcp.Spec.CloudProfile = baseCloudProfileSpec()
		mcp.Spec.MachineImageUpdates = []v1alpha1.MachineImageUpdate{update}
		Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())

		expectReconcileStatus(ctx, &mcp, v1alpha1.SucceededReconcileStatus)
		Expect(versionsByMachineImage(getCloudProfile(ctx, mcp.Name), "the-image")).To(ConsistOf(versions))
	})

	DescribeTable("rejects malformed blocklist/allowlist entries at admission",
		func(ctx SpecContext, cfg *v1alpha1.MachineImageConfig, wantField string) {
			var mcp v1alpha1.ManagedCloudProfile
			mcp.Name = "test-oci-invalid-config"
			mcp.Spec.CloudProfile = baseCloudProfileSpec()
			mcp.Spec.MachineImageUpdates = []v1alpha1.MachineImageUpdate{ociUpdateWithConfig(cfg)}

			err := k8sClient.Create(ctx, &mcp)
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected an Invalid error, got %v", err)
			Expect(err).To(MatchError(ContainSubstring(wantField)))
		},
		Entry("allowlist pattern with a non-numeric component",
			&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{"2150.x"}}, "allowedVersionPatterns"),
		Entry("allowlist pattern with too many components",
			&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{"2150.1.0.0"}}, "allowedVersionPatterns"),
		Entry("allowlist pattern with a leading zero",
			&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{"02150.*"}}, "allowedVersionPatterns"),
		Entry("allowlist entry with an invalid second term",
			&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{">=2150.14.0 2150.x"}}, "allowedVersionPatterns"),
		Entry("allowlist entry with an unsupported operator in the second term",
			&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{">=2150.14.0 <=2200.0.0"}}, "allowedVersionPatterns"),
		Entry("allowlist upper bound with a wildcard",
			&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{"<2200.*"}}, "allowedVersionPatterns"),
		Entry("allowlist upper bound with an omitted component",
			&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{"<2200.0"}}, "allowedVersionPatterns"),
		Entry("allowlist upper bound that is not a version",
			&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{"<"}}, "allowedVersionPatterns"),
		Entry("allowlist <= operator",
			&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{"<=2200.0.0"}}, "allowedVersionPatterns"),
		Entry("allowlist upper bound too large to parse",
			&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{"<99999999999999999999.0.0"}}, "allowedVersionPatterns"),
		Entry("allowlist entry with a double space between terms",
			&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{">=2150.14.0  2150.*"}}, "allowedVersionPatterns"),
		Entry("allowlist entry with a trailing space",
			&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{"2150.* "}}, "allowedVersionPatterns"),
		Entry("allowlist entry with a leading space",
			&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{" 2150.*"}}, "allowedVersionPatterns"),
		Entry("allowlist component too large to parse",
			&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{">=99999999999999999999.0.0"}}, "allowedVersionPatterns"),
		Entry("allowlist glob component too large to parse",
			&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{"1234567890.*"}}, "allowedVersionPatterns"),
		Entry("allowlist with the unsupported > operator",
			&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{">2150.14.0"}}, "allowedVersionPatterns"),
		Entry("allowlist comparison with a trailing wildcard",
			&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{">2150.14.*"}}, "allowedVersionPatterns"),
		Entry("allowlist comparison with an omitted component",
			&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{">=2150.14"}}, "allowedVersionPatterns"),
		Entry("allowlist comparison with only a major",
			&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{">2150"}}, "allowedVersionPatterns"),
		Entry("allowlist comparison with a wildcard major",
			&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{">*"}}, "allowedVersionPatterns"),
		Entry("allowlist comparison with a wildcard before a fixed component",
			&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{">2150.*.3"}}, "allowedVersionPatterns"),
		Entry("allowlist comparison with too many components",
			&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{">2150.1.0.0"}}, "allowedVersionPatterns"),
		Entry("allowlist comparison without a version",
			&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{">="}}, "allowedVersionPatterns"),
		Entry("allowlist with an unsupported operator",
			&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{"<2150"}}, "allowedVersionPatterns"),
		Entry("empty allowlist pattern",
			&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{""}}, "allowedVersionPatterns"),
		Entry("blocked version that is not a semantic version",
			&v1alpha1.MachineImageConfig{BlockedVersions: []string{"not-a-version"}}, "blockedVersions"),
		Entry("blocked version with a wildcard",
			&v1alpha1.MachineImageConfig{BlockedVersions: []string{"2150.*"}}, "blockedVersions"),
		Entry("blocked version with only two components",
			&v1alpha1.MachineImageConfig{BlockedVersions: []string{"2150.10"}}, "blockedVersions"),
	)

	It("accepts semantic blocked versions and wildcard allowlist patterns at admission", func(ctx SpecContext) {
		var mcp v1alpha1.ManagedCloudProfile
		mcp.Name = "test-oci-valid-config"
		mcp.Spec.CloudProfile = baseCloudProfileSpec()
		mcp.Spec.MachineImageUpdates = []v1alpha1.MachineImageUpdate{ociUpdateWithConfig(&v1alpha1.MachineImageConfig{
			BlockedVersions: []string{"2150.10.0", "1.0.1+abc", "1.0.1_abc", "1890.0.0-sci-usi", "1.2.3-rc.1+build.5"},
			AllowedVersionPatterns: []string{"2150", "2150.*", "2150.1.0", "*.*.*", "*", "0.*", ">=2150.14.0", ">=2150.14.3", ">=0.0.0",
				">=2150.14.0 2150.*", "2150.* *.14.*", ">=2150.14.0 >=2150.15.0 2150.*",
				"<2200.0.0", "<0.0.0", ">=2150.14.0 <2200.0.0", "<2200.0.0 >=2150.14.0 2150.*"},
		})}
		Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())
		Expect(k8sClient.Delete(ctx, &mcp)).To(Succeed())
	})

	It("reconciles an image without config and without any Shoot-dependent feature", func(ctx SpecContext) {
		// Regression: with no config, GC or Kubernetes updates the Shoots are never
		// listed, so the lifecycle must cope with a nil ShootList.
		var mcp v1alpha1.ManagedCloudProfile
		mcp.Name = "test-oci-no-config"
		mcp.Spec.CloudProfile = baseCloudProfileSpec()
		mcp.Spec.MachineImageUpdates = []v1alpha1.MachineImageUpdate{ociUpdateWithConfig(nil)}
		Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())

		expectReconcileStatus(ctx, &mcp, v1alpha1.SucceededReconcileStatus)
		cloudProfile := getCloudProfile(ctx, mcp.Name)
		Expect(versionsByMachineImage(cloudProfile, "the-image")).To(ConsistOf("1.0.0", "1.0.1+abc"))

		Expect(k8sClient.Delete(ctx, &mcp)).To(Succeed())
		Expect(k8sClient.Delete(ctx, cloudProfile)).To(Succeed())
	})

	It("reports failure when filters remove every source version", func(ctx SpecContext) {
		var mcp v1alpha1.ManagedCloudProfile
		mcp.Name = "test-oci-filters-empty"
		mcp.Spec.CloudProfile = baseCloudProfileSpec()
		mcp.Spec.MachineImageUpdates = []v1alpha1.MachineImageUpdate{
			{
				Enrichment: keppelEnrichment(orasRepoName("repo")),
				Source: v1alpha1.MachineImageUpdateSource{
					OCI: &v1alpha1.OCI{
						Registry:   registryAddr,
						Repository: orasRepoName("repo"),
						Insecure:   true,
					},
				},
				Provider: v1alpha1.MachineImageUpdateProvider{
					IroncoreMetal: &v1alpha1.MachineImagesUpdateProviderIroncoreMetal{
						Registry:   registryAddr,
						Repository: orasRepoName("repo"),
					},
				},
				ImageName: "the-image",
				// No source version matches major 9999 and none is referenced by a
				// Shoot, so the allowlist removes everything. The image would end
				// up with no versions, which the CloudProfile validation rejects,
				// so the reconcile is reported as failed.
				Config: &v1alpha1.MachineImageConfig{
					AllowedVersionPatterns: []string{"9999.*"},
				},
			},
		}
		Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())

		expectReconcileStatus(ctx, &mcp, v1alpha1.FailedReconcileStatus)

		Expect(k8sClient.Delete(ctx, &mcp)).To(Succeed())
	})

	It("keeps existing images when machine image updates are paused", func(ctx SpecContext) {
		keptVersion := "4242.0.0"

		// Simulate a previously reconciled CloudProfile whose ProviderConfig already
		// carries the runtime-discovered image mappings. These live only in the
		// CloudProfile (not the MCP), so a paused reconcile must preserve them.
		var cloudProfile gardenerv1beta1.CloudProfile
		cloudProfile.Name = "test-paused"
		cloudProfile.Spec.Regions = []gardenerv1beta1.Region{{Name: "foo"}}
		cloudProfile.Spec.MachineTypes = []gardenerv1beta1.MachineType{{Name: "baz"}}
		cloudProfile.Spec.MachineImages = []gardenerv1beta1.MachineImage{
			{
				Name: "the-image",
				Versions: []gardenerv1beta1.MachineImageVersion{
					{Version: keptVersion, Architectures: []string{"amd64"}},
				},
			},
		}
		var storedCfg providercfg.CloudProfileConfig
		storedCfg.MachineImages = []providercfg.MachineImages{
			{
				Name: "the-image",
				Versions: []providercfg.MachineImageVersion{
					{Image: "repo/the-image:" + keptVersion},
				},
			},
		}
		storedRaw, err := json.Marshal(storedCfg)
		Expect(err).To(Succeed())
		cloudProfile.Spec.ProviderConfig = &runtime.RawExtension{Raw: storedRaw}
		Expect(k8sClient.Create(ctx, &cloudProfile)).To(Succeed())

		var mcp v1alpha1.ManagedCloudProfile
		mcp.Name = "test-paused"
		mcp.Spec.MachineImagesPaused = true
		// The MCP itself carries no provider machineImages (mirrors production): the
		// mappings are discovered at runtime, so if pause did not restore the stored
		// ProviderConfig it would be wiped to an empty list.
		mcp.Spec.CloudProfile = baseCloudProfileSpec(
			gardenerv1beta1.MachineImage{
				Name: "the-image",
				Versions: []gardenerv1beta1.MachineImageVersion{
					{Version: keptVersion, Architectures: []string{"amd64"}},
				},
			},
		)
		mcp.Spec.MachineImageUpdates = []v1alpha1.MachineImageUpdate{
			{
				Enrichment: keppelEnrichment(orasRepoName("repo")),
				Source: v1alpha1.MachineImageUpdateSource{
					OCI: &v1alpha1.OCI{
						Registry:   registryAddr,
						Repository: orasRepoName("repo"),
						Insecure:   true,
					},
				},
				Provider: v1alpha1.MachineImageUpdateProvider{
					IroncoreMetal: &v1alpha1.MachineImagesUpdateProviderIroncoreMetal{
						Registry:   registryAddr,
						Repository: orasRepoName("repo"),
					},
				},
				ImageName: "the-image",
			},
		}
		Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())

		expectReconcileStatus(ctx, &mcp, v1alpha1.SucceededReconcileStatus)
		expectAppliedCondition(&mcp, metav1.ConditionTrue)

		updated := getCloudProfile(ctx, mcp.Name)
		mi := updated.Spec.MachineImages
		Expect(mi).To(HaveLen(1))
		Expect(mi[0].Name).To(Equal("the-image"))
		// The updater was skipped, so the base version is kept and the OCI source
		// versions (1.0.0, 1.0.1+abc) were never fetched.
		vers := mi[0].Versions
		Expect(vers).To(HaveLen(1))
		Expect(vers[0].Version).To(Equal(keptVersion))

		// The stored ProviderConfig mappings must survive the paused reconcile rather
		// than being wiped to an empty list.
		Expect(updated.Spec.ProviderConfig).ToNot(BeNil())
		var gotCfg providercfg.CloudProfileConfig
		Expect(json.Unmarshal(updated.Spec.ProviderConfig.Raw, &gotCfg)).To(Succeed())
		Expect(gotCfg.MachineImages).To(HaveLen(1))
		Expect(gotCfg.MachineImages[0].Name).To(Equal("the-image"))
		Expect(gotCfg.MachineImages[0].Versions).To(HaveLen(1))
		Expect(gotCfg.MachineImages[0].Versions[0].Image).To(Equal("repo/the-image:" + keptVersion))

		Expect(k8sClient.Delete(ctx, &mcp)).To(Succeed())
		Expect(k8sClient.Delete(ctx, updated)).To(Succeed())
	})

	It("preserves images and provider config but still applies base-spec changes when paused", func(ctx SpecContext) {
		var mcp v1alpha1.ManagedCloudProfile
		mcp.Name = "test-paused-preserve"
		mcp.Spec.CloudProfile = baseCloudProfileSpec()
		mcp.Spec.MachineImageUpdates = []v1alpha1.MachineImageUpdate{
			{
				Enrichment: keppelEnrichment(orasRepoName("repo")),
				Source: v1alpha1.MachineImageUpdateSource{
					OCI: &v1alpha1.OCI{
						Registry:   registryAddr,
						Repository: orasRepoName("repo"),
						Insecure:   true,
					},
				},
				Provider: v1alpha1.MachineImageUpdateProvider{
					IroncoreMetal: &v1alpha1.MachineImagesUpdateProviderIroncoreMetal{
						Registry:   registryAddr,
						Repository: orasRepoName("repo"),
					},
				},
				ImageName: "the-image",
			},
		}
		Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())
		expectReconcileStatus(ctx, &mcp, v1alpha1.SucceededReconcileStatus)

		// Snapshot what the first (unpaused) reconcile produced.
		before := getCloudProfile(ctx, mcp.Name)
		wantImages := before.Spec.MachineImages
		wantProviderConfig := before.Spec.ProviderConfig

		// Pause image updates, remove the update source, and also change a base-spec
		// field (add a machine type). The paused reconcile must keep the machine
		// images and provider config untouched while still applying the base-spec change.
		Eventually(func(g Gomega) {
			var latest v1alpha1.ManagedCloudProfile
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(&mcp), &latest)).To(Succeed())
			latest.Spec.MachineImagesPaused = true
			latest.Spec.MachineImageUpdates = nil
			usable := true
			latest.Spec.CloudProfile.MachineTypes = append(latest.Spec.CloudProfile.MachineTypes, gardenerv1beta1.MachineType{
				Name:         "extra",
				Architecture: &amd64,
				Usable:       &usable,
			})
			g.Expect(k8sClient.Update(ctx, &latest)).To(Succeed())
		}).Should(Succeed())

		// Wait until the base-spec change lands, then assert images/provider config are preserved.
		Eventually(func(g Gomega) {
			after := getCloudProfile(ctx, mcp.Name)
			g.Expect(after.Spec.MachineTypes).To(ContainElement(HaveField("Name", "extra")))
		}).Should(Succeed())

		after := getCloudProfile(ctx, mcp.Name)
		Expect(after.Spec.MachineImages).To(Equal(wantImages))
		Expect(after.Spec.ProviderConfig).To(Equal(wantProviderConfig))

		Expect(k8sClient.Delete(ctx, &mcp)).To(Succeed())
		Expect(k8sClient.Delete(ctx, after)).To(Succeed())
	})

	It("fetches a secret for the OCI source", func(ctx SpecContext) {
		var secret corev1.Secret
		secret.Name = "oci"
		secret.Namespace = metav1.NamespaceDefault
		secret.Data = map[string][]byte{"password": []byte("pass")}
		Expect(k8sClient.Create(ctx, &secret)).To(Succeed())

		var mcp v1alpha1.ManagedCloudProfile
		mcp.Name = "test-secret"
		mcp.Spec.CloudProfile = baseCloudProfileSpec()
		mcp.Spec.MachineImageUpdates = []v1alpha1.MachineImageUpdate{
			{
				Enrichment: keppelEnrichment(orasRepoName("repo")),
				Source: v1alpha1.MachineImageUpdateSource{
					OCI: &v1alpha1.OCI{
						Registry:   registryAddr,
						Repository: orasRepoName("repo"),
						Insecure:   true,
						Username:   "user",
						Password: v1alpha1.SecretReference{
							Name:      "oci",
							Namespace: metav1.NamespaceDefault,
							Key:       "password",
						},
					},
				},
				Provider: v1alpha1.MachineImageUpdateProvider{
					IroncoreMetal: &v1alpha1.MachineImagesUpdateProviderIroncoreMetal{
						Registry:   registryAddr,
						Repository: orasRepoName("repo"),
					},
				},
				ImageName: "the-image",
			},
		}
		Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())

		expectReconcileStatus(ctx, &mcp, v1alpha1.SucceededReconcileStatus)
		expectAppliedCondition(&mcp, metav1.ConditionTrue)

		cloudProfile := getCloudProfile(ctx, mcp.Name)
		Expect(cloudProfile.Spec.MachineImages).To(HaveLen(1))

		Expect(k8sClient.Delete(ctx, &mcp)).To(Succeed())
		Expect(k8sClient.Delete(ctx, cloudProfile)).To(Succeed())
		Expect(k8sClient.Delete(ctx, &secret)).To(Succeed())
	})

	It("deletes old machine image versions not referenced by any Shoot", func(ctx SpecContext) {
		var mcp v1alpha1.ManagedCloudProfile
		mcp.Name = "gc-mcp"

		oldVersion := "0.1.0"
		newVersion := "1.0.0"

		const gcRepo = "account/gc-repo"
		pushImage(ctx, gcRepo, oldVersion, nil)
		pushImage(ctx, gcRepo, newVersion, nil)
		keppelAPI.setPushed(gcRepo, oldVersion, publishedAgo(48*time.Hour))

		// Both versions come from the source so they flow through the GC filter.
		// The base declares no machine images (hand-declared base images are never
		// GC'd, and an entry with nil Versions is rejected by the CRD).
		mcp.Spec.CloudProfile = baseCloudProfileSpec()

		mcp.Spec.MachineImageUpdates = []v1alpha1.MachineImageUpdate{
			{
				ImageName:  "gc-image",
				Enrichment: keppelEnrichment(gcRepo),
				Source: v1alpha1.MachineImageUpdateSource{
					OCI: &v1alpha1.OCI{
						Registry:   registryAddr,
						Repository: gcRepo,
						Insecure:   true,
					},
				},
				Provider: v1alpha1.MachineImageUpdateProvider{
					IroncoreMetal: &v1alpha1.MachineImagesUpdateProviderIroncoreMetal{
						Registry:   registryAddr,
						Repository: gcRepo,
					},
				},
			},
		}

		setGC(&mcp, &v1alpha1.GarbageCollectionConfig{
			Enabled: true,
			MaxAge:  metav1.Duration{Duration: 24 * time.Hour},
		})

		Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())

		shoot := &gardenerv1beta1.Shoot{
			Name:      "test-shoot",
			Namespace: metav1.NamespaceDefault,
			Spec: gardenerv1beta1.ShootSpec{
				CloudProfile: &gardenerv1beta1.CloudProfileReference{
					Name: mcp.Name,
				},
				Provider: gardenerv1beta1.Provider{
					Workers: []gardenerv1beta1.Worker{
						{
							Name: "worker1",
							Machine: gardenerv1beta1.Machine{
								Image: &gardenerv1beta1.ShootMachineImage{
									Name:    "gc-image",
									Version: &newVersion,
								},
							},
						},
					},
				},
			},
		}
		Expect(k8sClient.Create(ctx, shoot)).To(Succeed())

		reconciler := &controllers.Reconciler{
			Client: k8sClient,
		}

		_, err := reconciler.Reconcile(ctx, ctrl.Request{
			Name: mcp.Name,
		})
		Expect(err).ToNot(HaveOccurred())

		Eventually(func(g Gomega) []string {
			var cp gardenerv1beta1.CloudProfile
			g.Expect(k8sClient.Get(ctx, client.ObjectKey{Name: mcp.Name}, &cp)).To(Succeed())

			var versions []string
			for _, mi := range cp.Spec.MachineImages {
				if mi.Name == "gc-image" {
					for _, v := range mi.Versions {
						versions = append(versions, v.Version)
					}
				}
			}
			return versions
		}, 10*time.Second, 200*time.Millisecond).
			Should(ConsistOf(newVersion))
	})

	It("withholds versions younger than the stabilization period, except Shoot-referenced ones", func(ctx SpecContext) {
		const stabRepo = "account/stab-repo"
		for _, tag := range []string{"1.0.0", "2.0.0", "3.0.0", "4.0.0"} {
			pushImage(ctx, stabRepo, tag, nil)
		}
		keppelAPI.setPushed(stabRepo, "1.0.0", publishedAgo(30*24*time.Hour))
		keppelAPI.setPushed(stabRepo, "2.0.0", publishedAgo(time.Hour))
		keppelAPI.setPushed(stabRepo, "3.0.0", publishedAgo(time.Hour))
		// The registry reports no push time for 4.0.0, so the source skips it.
		keppelAPI.setPushed(stabRepo, "4.0.0", time.Time{})

		var mcp v1alpha1.ManagedCloudProfile
		mcp.Name = "stabilization-mcp"
		mcp.Spec.CloudProfile = baseCloudProfileSpec()
		mcp.Spec.MachineImageUpdates = []v1alpha1.MachineImageUpdate{{
			ImageName:  "stab-image",
			Enrichment: keppelEnrichment(stabRepo),
			Source: v1alpha1.MachineImageUpdateSource{
				OCI: &v1alpha1.OCI{Registry: registryAddr, Repository: stabRepo, Insecure: true},
			},
			Provider: v1alpha1.MachineImageUpdateProvider{
				IroncoreMetal: &v1alpha1.MachineImagesUpdateProviderIroncoreMetal{Registry: registryAddr, Repository: stabRepo},
			},
			Config: &v1alpha1.MachineImageConfig{Classification: &v1alpha1.ClassificationConfig{
				StabilizationPeriod: &metav1.Duration{Duration: 168 * time.Hour},
			}},
		}}
		Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())

		// Shoots are listed when a stabilization period is configured, so a young
		// version that a Shoot already runs must survive the filter.
		Expect(k8sClient.Create(ctx, referencingShoot("stab-shoot", mcp.Name, "stab-image", "3.0.0"))).To(Succeed())

		reconciler := &controllers.Reconciler{
			Client: k8sClient,
		}
		_, err := reconciler.Reconcile(ctx, ctrl.Request{Name: mcp.Name})
		Expect(err).ToNot(HaveOccurred())

		cp := getCloudProfile(ctx, mcp.Name)
		Expect(versionsByMachineImage(cp, "stab-image")).To(ConsistOf("1.0.0", "3.0.0"))

		Expect(k8sClient.Delete(ctx, &mcp)).To(Succeed())
		Expect(k8sClient.Delete(ctx, cp)).To(Succeed())
	})

	It("skips garbage collection when machine image updates are paused", func(ctx SpecContext) {
		var mcp v1alpha1.ManagedCloudProfile
		mcp.Name = "gc-paused-mcp"

		oldVersion := "0.1.0"
		newVersion := "1.0.0"

		mcp.Spec.MachineImagesPaused = true
		mcp.Spec.CloudProfile = baseCloudProfileSpec(
			gardenerv1beta1.MachineImage{
				Name: "gc-image",
				Versions: []gardenerv1beta1.MachineImageVersion{
					{Version: oldVersion, Architectures: []string{"amd64"}},
					{Version: newVersion, Architectures: []string{"amd64"}},
				},
			},
		)
		mcp.Spec.MachineImageUpdates = []v1alpha1.MachineImageUpdate{
			{
				ImageName:  "gc-image",
				Enrichment: keppelEnrichment(orasRepoName("repo")),
				Source: v1alpha1.MachineImageUpdateSource{
					OCI: &v1alpha1.OCI{
						Registry:   registryAddr,
						Repository: orasRepoName("repo"),
						Insecure:   true,
					},
				},
				Provider: v1alpha1.MachineImageUpdateProvider{
					IroncoreMetal: &v1alpha1.MachineImagesUpdateProviderIroncoreMetal{
						Registry:   registryAddr,
						Repository: orasRepoName("repo"),
					},
				},
			},
		}
		setGC(&mcp, &v1alpha1.GarbageCollectionConfig{
			Enabled: true,
			MaxAge:  metav1.Duration{Duration: 24 * time.Hour},
		})
		Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())

		reconciler := &controllers.Reconciler{
			Client: k8sClient,
		}

		// The suite's background manager also reconciles this MCP, so it may create
		// the CloudProfile before this manual reconcile does. Both produce identical
		// content, so an AlreadyExists from losing that race is benign; retry until
		// the manual reconcile observes a consistent state.
		Eventually(func(g Gomega) {
			_, err := reconciler.Reconcile(ctx, ctrl.Request{Name: mcp.Name})
			g.Expect(err).ToNot(HaveOccurred())
		}, 10*time.Second, 200*time.Millisecond).Should(Succeed())

		// Wait for the CloudProfile to exist with both versions, then confirm GC
		// never removes the unreferenced, stale oldVersion while paused.
		Eventually(func(g Gomega) []string {
			var cp gardenerv1beta1.CloudProfile
			g.Expect(k8sClient.Get(ctx, client.ObjectKey{Name: mcp.Name}, &cp)).To(Succeed())
			return versionsByMachineImage(&cp, "gc-image")
		}, 10*time.Second, 200*time.Millisecond).
			Should(ConsistOf(oldVersion, newVersion))

		Consistently(func(g Gomega) []string {
			var cp gardenerv1beta1.CloudProfile
			g.Expect(k8sClient.Get(ctx, client.ObjectKey{Name: mcp.Name}, &cp)).To(Succeed())
			return versionsByMachineImage(&cp, "gc-image")
		}, 2*time.Second, 200*time.Millisecond).
			Should(ConsistOf(oldVersion, newVersion))
	})

	It("preserves old machine image versions referenced by Shoot worker pools", func(ctx SpecContext) {
		version := "1.0.0"

		var cloudProfile gardenerv1beta1.CloudProfile
		cloudProfile.Name = "test-gc-preserve"
		cloudProfile.Spec.Regions = []gardenerv1beta1.Region{{Name: "foo"}}
		cloudProfile.Spec.MachineTypes = []gardenerv1beta1.MachineType{{Name: "baz"}}
		cloudProfile.Spec.MachineImages = []gardenerv1beta1.MachineImage{
			{
				Name: "preserve-image",
				Versions: []gardenerv1beta1.MachineImageVersion{
					{Version: "1.0.0", Architectures: []string{amd64}},
					{Version: "2.0.0", Architectures: []string{amd64}},
					{Version: "3.0.0", Architectures: []string{amd64}},
				},
			},
		}
		Expect(k8sClient.Create(ctx, &cloudProfile)).To(Succeed())

		var shoot gardenerv1beta1.Shoot
		shoot.Name = "test-shoot-preserve"
		shoot.Namespace = metav1.NamespaceDefault
		shoot.Spec.CloudProfile = &gardenerv1beta1.CloudProfileReference{
			Name: cloudProfile.Name,
		}
		shoot.Spec.Provider.Workers = []gardenerv1beta1.Worker{
			{
				Name: "worker1",
				Machine: gardenerv1beta1.Machine{
					Image: &gardenerv1beta1.ShootMachineImage{
						Name:    "preserve-image",
						Version: &version,
					},
				},
			},
		}
		Expect(k8sClient.Create(ctx, &shoot)).To(Succeed())

		var mcp v1alpha1.ManagedCloudProfile
		mcp.Name = "test-gc-preserve"
		mcp.Spec.CloudProfile = baseCloudProfileSpec(
			gardenerv1beta1.MachineImage{
				Name: "preserve-image",
				Versions: []gardenerv1beta1.MachineImageVersion{
					{Version: "1.0.0", Architectures: []string{amd64}},
					{Version: "2.0.0", Architectures: []string{amd64}},
					{Version: "3.0.0", Architectures: []string{amd64}},
				},
			},
		)
		mcp.Spec.MachineImageUpdates = []v1alpha1.MachineImageUpdate{
			{
				ImageName:  "preserve-image",
				Enrichment: keppelEnrichment(orasRepoName("repo")),
				Source: v1alpha1.MachineImageUpdateSource{
					OCI: &v1alpha1.OCI{
						Registry:   registryAddr,
						Repository: orasRepoName("repo"),
						Insecure:   true,
					},
				},
				Provider: v1alpha1.MachineImageUpdateProvider{
					IroncoreMetal: &v1alpha1.MachineImagesUpdateProviderIroncoreMetal{
						Registry:   registryAddr,
						Repository: orasRepoName("repo"),
					},
				},
			},
		}

		setGC(&mcp, &v1alpha1.GarbageCollectionConfig{
			Enabled: true,
			MaxAge:  metav1.Duration{Duration: time.Second},
		})

		Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())

		// The source versions (1.0.0 and 1.0.1+abc) are an hour old, past the 1s
		// GC window. The Shoot references 1.0.0, so it is protected; 1.0.1+abc is
		// collected. The base-declared versions are never collected.
		expectReconcileStatus(ctx, &mcp, v1alpha1.SucceededReconcileStatus)

		Eventually(func(g Gomega) []string {
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(&cloudProfile), &cloudProfile)).To(Succeed())

			var versions []string
			for _, v := range cloudProfile.Spec.MachineImages[0].Versions {
				versions = append(versions, v.Version)
			}
			return versions
		}).Should(ConsistOf("1.0.0", "2.0.0", "3.0.0"))
	})

	It("preserves machine image versions referenced by Shoot workers", func(ctx SpecContext) {
		version := "1.0.0"

		cp := &gardenerv1beta1.CloudProfile{
			Name: "test-shoot-preserve",
			Spec: gardenerv1beta1.CloudProfileSpec{
				Regions:      []gardenerv1beta1.Region{{Name: "foo"}},
				MachineTypes: []gardenerv1beta1.MachineType{{Name: "baz"}},
				MachineImages: []gardenerv1beta1.MachineImage{
					{
						Name: "shoot-preserve-image",
						Versions: []gardenerv1beta1.MachineImageVersion{
							{Version: "1.0.0", Architectures: []string{amd64}},
						},
					},
				},
			},
		}
		Expect(k8sClient.Create(ctx, cp)).To(Succeed())

		shoot := &gardenerv1beta1.Shoot{
			Name:      "test-shoot",
			Namespace: metav1.NamespaceDefault,
			Spec: gardenerv1beta1.ShootSpec{
				CloudProfile: &gardenerv1beta1.CloudProfileReference{Name: cp.Name},
				Provider: gardenerv1beta1.Provider{
					Workers: []gardenerv1beta1.Worker{
						{
							Name: "worker1",
							Machine: gardenerv1beta1.Machine{
								Image: &gardenerv1beta1.ShootMachineImage{
									Name:    "shoot-preserve-image",
									Version: &version,
								},
							},
						},
					},
				},
			},
		}
		Expect(k8sClient.Create(ctx, shoot)).To(Succeed())

		// 1.0.1_abc is old enough to be garbage collected; 1.0.0 is not.
		keppelAPI.setPushed(orasRepoName("repo"), "1.0.1_abc", publishedAgo(48*time.Hour))

		mcp := &v1alpha1.ManagedCloudProfile{
			Name: "test-shoot-preserve",
			Spec: v1alpha1.ManagedCloudProfileSpec{
				GarbageCollection: &v1alpha1.GarbageCollectionConfig{
					Enabled: true,
					MaxAge:  metav1.Duration{Duration: 0},
				},
				CloudProfile: baseCloudProfileSpec(
					gardenerv1beta1.MachineImage{
						Name: "shoot-preserve-image",
						Versions: []gardenerv1beta1.MachineImageVersion{
							{Version: "1.0.0", Architectures: []string{amd64}},
						},
					},
				),
				MachineImageUpdates: []v1alpha1.MachineImageUpdate{
					{
						ImageName:  "shoot-preserve-image",
						Enrichment: keppelEnrichment(orasRepoName("repo")),
						Source: v1alpha1.MachineImageUpdateSource{
							OCI: &v1alpha1.OCI{
								Registry:   registryAddr,
								Repository: orasRepoName("repo"),
								Insecure:   true,
							},
						},
						Provider: v1alpha1.MachineImageUpdateProvider{
							IroncoreMetal: &v1alpha1.MachineImagesUpdateProviderIroncoreMetal{
								Registry:   registryAddr,
								Repository: orasRepoName("repo"),
							},
						},
					},
				},
			},
		}
		Expect(k8sClient.Create(ctx, mcp)).To(Succeed())

		reconciler := &controllers.Reconciler{
			Client: k8sClient,
		}

		req := ctrl.Request{
			Name: mcp.Name,
		}

		res, err := reconciler.Reconcile(context.Background(), req)
		Expect(err).ToNot(HaveOccurred())
		Expect(res.RequeueAfter).To(Equal(5 * time.Minute))

		Eventually(func(g Gomega) []string {
			updated := &gardenerv1beta1.CloudProfile{}
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cp), updated)).To(Succeed())

			var versions []string
			for _, mi := range updated.Spec.MachineImages {
				if mi.Name == "shoot-preserve-image" {
					for _, v := range mi.Versions {
						versions = append(versions, v.Version)
					}
				}
			}
			return versions
		}).Should(And(
			ContainElement("1.0.0"),
			Not(ContainElement("1.0.1+abc")),
		))
	})

	It("handles invalid OCI registry for GC", func(ctx SpecContext) {
		var mcp v1alpha1.ManagedCloudProfile
		mcp.Name = "test-gc-invalid-registry"
		mcp.Spec.CloudProfile = baseCloudProfileSpec()
		mcp.Spec.MachineImageUpdates = []v1alpha1.MachineImageUpdate{
			{
				ImageName:  "test-image",
				Enrichment: keppelEnrichment(orasRepoName("repository")),
				Source: v1alpha1.MachineImageUpdateSource{
					OCI: &v1alpha1.OCI{
						Registry:   "invalid://registry",
						Repository: orasRepoName("repository"),
						Insecure:   true,
					},
				},
			},
		}
		setGC(&mcp, &v1alpha1.GarbageCollectionConfig{
			Enabled: true,
			MaxAge:  metav1.Duration{Duration: 3600000000000},
		})
		Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())

		expectReconcileStatus(ctx, &mcp, v1alpha1.FailedReconcileStatus)
		expectAppliedCondition(&mcp, metav1.ConditionFalse,
			HaveField("Reason", "ApplyFailed"),
			HaveField("Message", ContainSubstring("Failed to apply CloudProfile: failed to initialize OCI source: invalid reference: invalid repository \"/registry/account/repository\"")),
		)

		Expect(k8sClient.Delete(ctx, &mcp)).To(Succeed())
	})

	It("skips the manifests of tags the allowlist excludes, except Shoot-referenced ones", func(ctx SpecContext) {
		const repository = "account/tag-filter"
		for _, tag := range []string{"2254.0.0", "2428.0.0", "2150.1.0"} {
			pushImage(ctx, repository, tag, nil)
		}
		manifestRequests.forget(repository)

		update := ociUpdateWithConfig(&v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{"2254.*"}})
		update.Source.OCI.Repository = repository
		update.Enrichment = keppelEnrichment(repository)
		var mcp v1alpha1.ManagedCloudProfile
		mcp.Name = "test-oci-tag-filter"
		mcp.Spec.CloudProfile = baseCloudProfileSpec()
		mcp.Spec.MachineImageUpdates = []v1alpha1.MachineImageUpdate{update}
		shoot := referencingShoot("tag-filter-shoot", mcp.Name, "the-image", "2150.1.0")
		Expect(k8sClient.Create(ctx, shoot)).To(Succeed())

		Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())
		expectReconcileStatus(ctx, &mcp, v1alpha1.SucceededReconcileStatus)

		Expect(manifestRequests.requested(repository, "2254.0.0")).To(BeTrue(), "allowed")
		Expect(manifestRequests.requested(repository, "2150.1.0")).To(BeTrue(), "excluded but Shoot-referenced")
		Expect(manifestRequests.requested(repository, "2428.0.0")).To(BeFalse(), "not allowlisted")

		Expect(k8sClient.Delete(ctx, shoot)).To(Succeed())
		Expect(k8sClient.Delete(ctx, &mcp)).To(Succeed())
		Expect(k8sClient.Delete(ctx, getCloudProfile(ctx, mcp.Name))).To(Succeed())
	})

	It("reports failure when GC version listing errors occur", func(ctx SpecContext) {
		// The repository exists, but the Keppel API fails for it.
		const failingRepo = "account/failing-repo"
		pushImage(ctx, failingRepo, "1.0.0", nil)
		keppelAPI.fail(failingRepo)

		var mcp v1alpha1.ManagedCloudProfile
		mcp.Name = "test-gc-list-error"
		mcp.Spec.CloudProfile = baseCloudProfileSpec()
		mcp.Spec.MachineImageUpdates = []v1alpha1.MachineImageUpdate{
			{
				ImageName:  "test-image",
				Enrichment: keppelEnrichment(failingRepo),
				Source: v1alpha1.MachineImageUpdateSource{
					OCI: &v1alpha1.OCI{
						Registry:   registryAddr,
						Repository: failingRepo,
						Insecure:   true,
					},
				},
				Provider: v1alpha1.MachineImageUpdateProvider{
					IroncoreMetal: &v1alpha1.MachineImagesUpdateProviderIroncoreMetal{
						Registry:   registryAddr,
						Repository: failingRepo,
					},
				},
			},
		}
		setGC(&mcp, &v1alpha1.GarbageCollectionConfig{
			Enabled: true,
			MaxAge:  metav1.Duration{Duration: 3600000000000},
		})
		Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())

		expectReconcileStatus(ctx, &mcp, v1alpha1.FailedReconcileStatus)
		expectAppliedCondition(&mcp, metav1.ConditionFalse,
			HaveField("Reason", "ApplyFailed"),
			HaveField("Message", And(
				ContainSubstring("Failed to apply CloudProfile: fetching machine images failed: enrichment 1 of 1: failed to fetch push times from"),
				ContainSubstring("keppel request failed with status 500"),
			)),
		)

		Expect(k8sClient.Delete(ctx, &mcp)).To(Succeed())
	})

	It("skips GC when no source is configured", func(ctx SpecContext) {
		var mcp v1alpha1.ManagedCloudProfile
		mcp.Name = "test-gc-no-source"
		mcp.Spec.CloudProfile = baseCloudProfileSpec(
			gardenerv1beta1.MachineImage{
				Name: "test-image",
				Versions: []gardenerv1beta1.MachineImageVersion{
					{Version: "1.0.0", Architectures: []string{"amd64"}},
				},
			},
		)
		Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())

		var cp gardenerv1beta1.CloudProfile
		Eventually(func(g Gomega) error {
			return k8sClient.Get(ctx, client.ObjectKey{Name: mcp.Name}, &cp)
		}).Should(Succeed())

		Expect(k8sClient.Get(ctx, client.ObjectKey{Name: mcp.Name}, &cp)).To(Succeed())
		Expect(cp.Spec.MachineImages).To(HaveLen(1))
		Expect(cp.Spec.MachineImages[0].Versions).To(HaveLen(1))

		Expect(k8sClient.Delete(ctx, &mcp)).To(Succeed())
	})

	It("reports failure when CloudProfile is already owned by another controller", func(ctx SpecContext) {
		var cloudProfile gardenerv1beta1.CloudProfile
		cloudProfile.Name = "test-owned"
		usable := true
		cloudProfile.Spec = gardenerv1beta1.CloudProfileSpec{
			Regions: []gardenerv1beta1.Region{{Name: "existing-region"}},
			MachineImages: []gardenerv1beta1.MachineImage{
				{
					Name: "existing-image",
					Versions: []gardenerv1beta1.MachineImageVersion{
						{Version: "1.0.0", Architectures: []string{"amd64"}},
					},
				},
			},
			MachineTypes: []gardenerv1beta1.MachineType{
				{Name: "existing-type", Architecture: &amd64, Usable: &usable},
			},
		}
		cloudProfile.OwnerReferences = []metav1.OwnerReference{
			{
				APIVersion: "v1",
				Kind:       "Dummy",
				Name:       "dummy-owner",
				UID:        "dummy-uid",
			},
		}
		Expect(k8sClient.Create(ctx, &cloudProfile)).To(Succeed())

		var mcp v1alpha1.ManagedCloudProfile
		mcp.Name = "test-owned"
		mcp.Spec.CloudProfile = baseCloudProfileSpec()
		Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())

		expectReconcileStatus(ctx, &mcp, v1alpha1.FailedReconcileStatus)
		Expect(mcp.Status.Conditions).To(ContainElement(SatisfyAll(
			HaveField("Type", controllers.CloudProfileAppliedConditionType),
			HaveField("Status", metav1.ConditionFalse),
		)))

		Expect(k8sClient.Delete(ctx, &mcp)).To(Succeed())
		Expect(k8sClient.Delete(ctx, &cloudProfile)).To(Succeed())
	})

	It("updates ProviderConfig when garbage collecting machine image versions", func(ctx SpecContext) {
		var cloudProfile gardenerv1beta1.CloudProfile
		cloudProfile.Name = "test-gc-provider-config"
		cloudProfile.Spec.Regions = []gardenerv1beta1.Region{{Name: "foo"}}
		cloudProfile.Spec.MachineTypes = []gardenerv1beta1.MachineType{{Name: "baz"}}
		cloudProfile.Spec.MachineImages = []gardenerv1beta1.MachineImage{
			{
				Name: "provider-config-image",
				Versions: []gardenerv1beta1.MachineImageVersion{
					{Version: "1.0.0", Architectures: []string{"amd64"}},
					{Version: "1.0.1+abc", Architectures: []string{"amd64"}},
				},
			},
		}

		var cfg providercfg.CloudProfileConfig
		cfg.MachineImages = []providercfg.MachineImages{
			{
				Name: "provider-config-image",
				Versions: []providercfg.MachineImageVersion{
					{Image: "repo/provider-config-image:1.0.0"},
					{Image: "repo/provider-config-image:1.0.1+abc"},
				},
			},
		}
		raw, err := json.Marshal(cfg)
		Expect(err).To(Succeed())
		cloudProfile.Spec.ProviderConfig = &runtime.RawExtension{Raw: raw}
		Expect(k8sClient.Create(ctx, &cloudProfile)).To(Succeed())

		var mcp v1alpha1.ManagedCloudProfile
		mcp.Name = "test-gc-provider-config"
		mcp.Spec.CloudProfile = baseCloudProfileSpec(
			gardenerv1beta1.MachineImage{
				Name: "provider-config-image",
				Versions: []gardenerv1beta1.MachineImageVersion{
					{Version: "1.0.0", Architectures: []string{"amd64"}},
					{Version: "1.0.1+abc", Architectures: []string{"amd64"}},
				},
			},
		)
		mcp.Spec.MachineImageUpdates = []v1alpha1.MachineImageUpdate{
			{
				ImageName:  "provider-config-image",
				Enrichment: keppelEnrichment("repo/provider-config-image"),
				Source: v1alpha1.MachineImageUpdateSource{
					OCI: &v1alpha1.OCI{
						Registry:   registryAddr,
						Repository: "repo/provider-config-image",
						Insecure:   true,
					},
				},
			},
		}
		setGC(&mcp, &v1alpha1.GarbageCollectionConfig{
			Enabled: true,
			MaxAge:  metav1.Duration{Duration: 0},
		})
		Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())

		expectReconcileStatus(ctx, &mcp, v1alpha1.FailedReconcileStatus)

		Eventually(func(g Gomega) []string {
			g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(&cloudProfile), &cloudProfile)).To(Succeed())
			if cloudProfile.Spec.ProviderConfig == nil {
				return []string{}
			}
			var updatedCfg providercfg.CloudProfileConfig
			if err := json.Unmarshal(cloudProfile.Spec.ProviderConfig.Raw, &updatedCfg); err != nil {
				return []string{}
			}
			for _, img := range updatedCfg.MachineImages {
				if img.Name == "provider-config-image" {
					images := make([]string, len(img.Versions))
					for i, v := range img.Versions {
						images[i] = v.Image
					}
					return images
				}
			}
			return []string{}
		}).Should(ConsistOf(
			"repo/provider-config-image:1.0.0",
			"repo/provider-config-image:1.0.1+abc",
		))

		Expect(k8sClient.Delete(ctx, &mcp)).To(Succeed())
		Expect(k8sClient.Delete(ctx, &cloudProfile)).To(Succeed())
	})

	It("preserves raw OCI tags backing a clean version referenced by a Shoot", func(ctx SpecContext) {
		// Shoot references clean version "2254.0.0"; GC must not delete the raw tag
		// "2254.0.0-baremetal-sci-usi-amd64" because it backs that clean version via capabilityFlavors.
		rawTag := "2254.0.0-baremetal-sci-usi-amd64"
		cleanVersion := "2254.0.0"

		cfg := providercfg.CloudProfileConfig{
			MachineImages: []providercfg.MachineImages{
				{
					Name: "cap-image",
					Versions: []providercfg.MachineImageVersion{
						{
							Version: cleanVersion,
							CapabilityFlavors: []providercfg.MachineImageFlavor{
								{Image: "repo/cap-image:" + rawTag},
							},
						},
					},
				},
			},
		}
		// The source lists only an unrelated tag, not rawTag the Shoot depends on.
		const capRepo = "account/cap-repo"
		pushImage(ctx, capRepo, "9.9.9", nil)

		raw, err := json.Marshal(cfg)
		Expect(err).To(Succeed())

		shoot := &gardenerv1beta1.Shoot{
			Name: "test-shoot-cap", Namespace: metav1.NamespaceDefault,
			Spec: gardenerv1beta1.ShootSpec{
				CloudProfile: &gardenerv1beta1.CloudProfileReference{Name: "test-gc-protect-flavors"},
				Provider: gardenerv1beta1.Provider{
					Workers: []gardenerv1beta1.Worker{
						{
							Name: "worker1",
							Machine: gardenerv1beta1.Machine{
								Image: &gardenerv1beta1.ShootMachineImage{
									Name:    "cap-image",
									Version: &cleanVersion,
								},
							},
						},
					},
				},
			},
		}
		Expect(k8sClient.Create(ctx, shoot)).To(Succeed())

		mcp := &v1alpha1.ManagedCloudProfile{
			Name: "test-gc-protect-flavors",
			Spec: v1alpha1.ManagedCloudProfileSpec{
				GarbageCollection: &v1alpha1.GarbageCollectionConfig{
					Enabled: true,
					MaxAge:  metav1.Duration{Duration: 0},
				},
				CloudProfile: func() v1alpha1.CloudProfileSpec {
					cp := baseCloudProfileSpec(
						gardenerv1beta1.MachineImage{
							Name: "cap-image",
							Versions: []gardenerv1beta1.MachineImageVersion{
								{Version: rawTag, Architectures: []string{"amd64"}},
								{Version: cleanVersion, Architectures: []string{"amd64"}},
							},
						},
					)
					cp.ProviderConfig = &runtime.RawExtension{Raw: raw}
					return cp
				}(),
				MachineImageUpdates: []v1alpha1.MachineImageUpdate{
					{
						ImageName:  "cap-image",
						Enrichment: keppelEnrichment(capRepo),
						Source: v1alpha1.MachineImageUpdateSource{
							OCI: &v1alpha1.OCI{
								Registry:   registryAddr,
								Repository: capRepo,
								Insecure:   true,
							},
						},
						Provider: v1alpha1.MachineImageUpdateProvider{
							IroncoreMetal: &v1alpha1.MachineImagesUpdateProviderIroncoreMetal{
								Registry:   registryAddr,
								Repository: capRepo,
							},
						},
					},
				},
			},
		}
		Expect(k8sClient.Create(ctx, mcp)).To(Succeed())

		r := &controllers.Reconciler{
			Client: k8sClient,
		}
		req := ctrl.Request{Name: mcp.Name}
		_, err = r.Reconcile(ctx, req)
		Expect(err).ToNot(HaveOccurred())

		cp := &gardenerv1beta1.CloudProfile{}
		Expect(k8sClient.Get(ctx, client.ObjectKey{Name: mcp.Name}, cp)).To(Succeed())

		// Raw tag must still be present in spec.machineImages because the Shoot protects it.
		versions := versionsByMachineImage(cp, "cap-image")
		Expect(versions).To(ContainElement(rawTag))

		// Flavor must still be present in providerConfig.
		Expect(cp.Spec.ProviderConfig).ToNot(BeNil())
		var updatedCfg providercfg.CloudProfileConfig
		Expect(json.Unmarshal(cp.Spec.ProviderConfig.Raw, &updatedCfg)).To(Succeed())
		var flavors []string
		for _, img := range updatedCfg.MachineImages {
			if img.Name == "cap-image" {
				for _, v := range img.Versions {
					for _, f := range v.CapabilityFlavors {
						flavors = append(flavors, f.Image)
					}
				}
			}
		}
		Expect(flavors).To(ContainElement("repo/cap-image:" + rawTag))

		Expect(k8sClient.Delete(ctx, mcp)).To(Succeed())
		Expect(k8sClient.Delete(ctx, shoot)).To(Succeed())
	})

	It("removes the capability flavor from spec.machineImages when its backing tag is garbage collected", func(ctx SpecContext) {
		// Two flavor-bearing source images share clean version "2254.0.0". The old
		// tag is stale+unreferenced so GC drops it from the source; the provider
		// then never emits its flavor, leaving only the new tag's flavor.
		oldTag := "2254.0.0-baremetal-sci-usi-amd64"
		newTag := "2254.0.0-baremetal-sci-pxe-amd64"
		cleanVersion := "2254.0.0"
		// Capabilities come from each image's feature_set through featureToCapabilityMap.
		featureMap := map[string]string{"_usi": "usi", "_pxe": "pxe"}
		newCaps := gardenerv1beta1.Capabilities{"architecture": {"amd64"}, "usi": {"false"}, "pxe": {"true"}}

		const repoName = "account/gc-flavor-repo"
		pushImage(ctx, repoName, oldTag, map[string]string{"version": cleanVersion, ossync.FeatureSetAnnotation: "_usi"})
		pushImage(ctx, repoName, newTag, map[string]string{"version": cleanVersion, ossync.FeatureSetAnnotation: "_pxe"})
		keppelAPI.setPushed(repoName, oldTag, publishedAgo(48*time.Hour))

		base := baseCloudProfileSpec()
		base.MachineCapabilities = []gardenerv1beta1.CapabilityDefinition{
			{Name: "architecture", Values: []string{"amd64"}},
			{Name: "usi", Values: []string{"true", "false"}},
			{Name: "pxe", Values: []string{"true", "false"}},
		}

		mcp := &v1alpha1.ManagedCloudProfile{
			Name: "test-gc-flavor-removal",
			Spec: v1alpha1.ManagedCloudProfileSpec{
				GarbageCollection: &v1alpha1.GarbageCollectionConfig{
					Enabled: true,
					MaxAge:  metav1.Duration{Duration: 24 * time.Hour},
				},
				CloudProfile: base,
				MachineImageUpdates: []v1alpha1.MachineImageUpdate{{
					ImageName:  "gc-flavor-image",
					Enrichment: keppelEnrichment(repoName),
					Source: v1alpha1.MachineImageUpdateSource{
						OCI: &v1alpha1.OCI{Registry: registryAddr, Repository: repoName, Insecure: true, FeatureToCapabilityMap: featureMap},
					},
					Provider: v1alpha1.MachineImageUpdateProvider{
						IroncoreMetal: &v1alpha1.MachineImagesUpdateProviderIroncoreMetal{
							Registry: "repo", Repository: "gc-flavor-image",
						},
					},
				}},
			},
		}
		Expect(k8sClient.Create(ctx, mcp)).To(Succeed())

		r := &controllers.Reconciler{
			Client:             k8sClient,
			EnableCapabilities: true,
		}
		_, err := r.Reconcile(ctx, ctrl.Request{Name: mcp.Name})
		Expect(err).ToNot(HaveOccurred())

		cp := &gardenerv1beta1.CloudProfile{}
		Expect(k8sClient.Get(ctx, client.ObjectKey{Name: mcp.Name}, cp)).To(Succeed())

		var specFlavors []gardenerv1beta1.MachineImageFlavor
		for _, mi := range cp.Spec.MachineImages {
			if mi.Name == "gc-flavor-image" {
				for _, v := range mi.Versions {
					if v.Version == cleanVersion {
						specFlavors = v.CapabilityFlavors
					}
				}
			}
		}
		Expect(specFlavors).To(HaveLen(1))
		Expect(specFlavors[0].Capabilities).To(Equal(newCaps))

		Expect(k8sClient.Delete(ctx, mcp)).To(Succeed())
	})

	It("deletes only old flavors from a clean version entry, keeping new ones", func(ctx SpecContext) {
		// Clean version "2254.0.0" has two source flavors: one old (GC'd), one recent
		// (kept). After GC both providerConfig and spec.machineImages must reflect
		// only the surviving flavor.
		oldTag := "2254.0.0-baremetal-sci-usi-amd64"
		newTag := "2254.0.0-baremetal-sci-usi-arm64"
		cleanVersion := "2254.0.0"
		// Capabilities come from each image's feature_set through featureToCapabilityMap.
		featureMap := map[string]string{"_usi": "usi"}
		newCaps := gardenerv1beta1.Capabilities{"architecture": {"arm64"}, "usi": {"true"}}

		const repoName = "account/multi-flavor-repo"
		pushImage(ctx, repoName, oldTag, map[string]string{"version": cleanVersion, ossync.FeatureSetAnnotation: "_usi"})
		pushImage(ctx, repoName, newTag, map[string]string{"version": cleanVersion, ossync.FeatureSetAnnotation: "_usi", ossync.ArchitectureCapability: "arm64"})
		keppelAPI.setPushed(repoName, oldTag, publishedAgo(48*time.Hour))

		base := baseCloudProfileSpec()
		base.MachineCapabilities = []gardenerv1beta1.CapabilityDefinition{
			{Name: "architecture", Values: []string{"amd64", "arm64"}},
			{Name: "usi", Values: []string{"true", "false"}},
		}

		mcp := &v1alpha1.ManagedCloudProfile{
			Name: "test-gc-partial-flavor",
			Spec: v1alpha1.ManagedCloudProfileSpec{
				GarbageCollection: &v1alpha1.GarbageCollectionConfig{
					Enabled: true,
					MaxAge:  metav1.Duration{Duration: 24 * time.Hour},
				},
				CloudProfile: base,
				MachineImageUpdates: []v1alpha1.MachineImageUpdate{
					{
						ImageName:  "multi-flavor-image",
						Enrichment: keppelEnrichment(repoName),
						Source: v1alpha1.MachineImageUpdateSource{
							OCI: &v1alpha1.OCI{
								Registry:               registryAddr,
								Repository:             repoName,
								Insecure:               true,
								FeatureToCapabilityMap: featureMap,
							},
						},
						Provider: v1alpha1.MachineImageUpdateProvider{
							IroncoreMetal: &v1alpha1.MachineImagesUpdateProviderIroncoreMetal{
								Registry:   "repo",
								Repository: "multi-flavor-image",
							},
						},
					},
				},
			},
		}
		Expect(k8sClient.Create(ctx, mcp)).To(Succeed())

		r := &controllers.Reconciler{
			Client:             k8sClient,
			EnableCapabilities: true,
		}
		_, err := r.Reconcile(ctx, ctrl.Request{Name: mcp.Name})
		Expect(err).ToNot(HaveOccurred())

		cp := &gardenerv1beta1.CloudProfile{}
		Expect(k8sClient.Get(ctx, client.ObjectKey{Name: mcp.Name}, cp)).To(Succeed())
		Expect(cp.Spec.ProviderConfig).ToNot(BeNil())
		var updatedCfg providercfg.CloudProfileConfig
		Expect(json.Unmarshal(cp.Spec.ProviderConfig.Raw, &updatedCfg)).To(Succeed())

		// Old flavor must be gone from providerConfig; new flavor must remain.
		var flavors []string
		for _, img := range updatedCfg.MachineImages {
			if img.Name == "multi-flavor-image" {
				for _, v := range img.Versions {
					if v.Version == cleanVersion {
						for _, f := range v.CapabilityFlavors {
							flavors = append(flavors, f.Image)
						}
					}
				}
			}
		}
		Expect(flavors).ToNot(ContainElement("repo/multi-flavor-image:" + oldTag))
		Expect(flavors).To(ContainElement("repo/multi-flavor-image:" + newTag))

		// Clean version entry must still be present in spec.machineImages (has remaining flavor).
		Expect(versionsByMachineImage(cp, "multi-flavor-image")).To(ContainElement(cleanVersion))

		// spec.machineImages clean version entry must have only the surviving flavor's capabilities.
		var specFlavors []gardenerv1beta1.MachineImageFlavor
		for _, mi := range cp.Spec.MachineImages {
			if mi.Name == "multi-flavor-image" {
				for _, v := range mi.Versions {
					if v.Version == cleanVersion {
						specFlavors = v.CapabilityFlavors
					}
				}
			}
		}
		Expect(specFlavors).To(HaveLen(1))
		Expect(specFlavors[0].Capabilities).To(Equal(newCaps))

		Expect(k8sClient.Delete(ctx, mcp)).To(Succeed())
	})

	It("cascade-deletes clean version entry when all its flavors are garbage collected", func(ctx SpecContext) {
		// The source image backing clean version "2254.0.0" is stale+unreferenced, so
		// GC drops it and the provider emits no entry for it. A second, fresh source
		// version keeps the image entry valid so we can assert the stale clean version
		// cascaded away while the fresh one survives.
		staleTag := "2254.0.0-baremetal-sci-usi-amd64"
		staleClean := "2254.0.0"
		freshTag := "2300.0.0-baremetal-sci-usi-amd64"
		freshClean := "2300.0.0"
		// Capabilities come from each image's feature_set through featureToCapabilityMap.
		featureMap := map[string]string{"_usi": "usi"}

		const repoName = "account/cascade-repo"
		for _, tag := range []struct{ name, clean string }{{staleTag, staleClean}, {freshTag, freshClean}} {
			pushImage(ctx, repoName, tag.name, map[string]string{"version": tag.clean, ossync.FeatureSetAnnotation: "_usi"})
		}
		keppelAPI.setPushed(repoName, staleTag, publishedAgo(48*time.Hour))

		base := baseCloudProfileSpec()
		base.MachineCapabilities = []gardenerv1beta1.CapabilityDefinition{
			{Name: "architecture", Values: []string{"amd64"}},
			{Name: "usi", Values: []string{"true", "false"}},
		}

		mcp := &v1alpha1.ManagedCloudProfile{
			Name: "test-gc-cascade",
			Spec: v1alpha1.ManagedCloudProfileSpec{
				GarbageCollection: &v1alpha1.GarbageCollectionConfig{
					Enabled: true,
					MaxAge:  metav1.Duration{Duration: 24 * time.Hour},
				},
				CloudProfile: base,
				MachineImageUpdates: []v1alpha1.MachineImageUpdate{
					{
						ImageName:  "cascade-image",
						Enrichment: keppelEnrichment(repoName),
						Source: v1alpha1.MachineImageUpdateSource{
							OCI: &v1alpha1.OCI{
								Registry:               registryAddr,
								Repository:             repoName,
								Insecure:               true,
								FeatureToCapabilityMap: featureMap,
							},
						},
						Provider: v1alpha1.MachineImageUpdateProvider{
							IroncoreMetal: &v1alpha1.MachineImagesUpdateProviderIroncoreMetal{
								Registry:   "repo",
								Repository: "cascade-image",
							},
						},
					},
				},
			},
		}
		Expect(k8sClient.Create(ctx, mcp)).To(Succeed())

		r := &controllers.Reconciler{
			Client:             k8sClient,
			EnableCapabilities: true,
		}
		_, err := r.Reconcile(ctx, ctrl.Request{Name: mcp.Name})
		Expect(err).ToNot(HaveOccurred())

		cp := &gardenerv1beta1.CloudProfile{}
		Expect(k8sClient.Get(ctx, client.ObjectKey{Name: mcp.Name}, cp)).To(Succeed())

		// Stale clean version (and its backing tag) cascaded away; fresh one remains.
		versions := versionsByMachineImage(cp, "cascade-image")
		Expect(versions).ToNot(ContainElement(staleClean))
		Expect(versions).ToNot(ContainElement(staleTag))
		Expect(versions).To(ContainElement(freshClean))

		// Same in providerConfig: no entry for the stale clean version.
		Expect(cp.Spec.ProviderConfig).ToNot(BeNil())
		var updatedCfg providercfg.CloudProfileConfig
		Expect(json.Unmarshal(cp.Spec.ProviderConfig.Raw, &updatedCfg)).To(Succeed())
		var providerVersions []string
		for _, img := range updatedCfg.MachineImages {
			if img.Name == "cascade-image" {
				for _, v := range img.Versions {
					providerVersions = append(providerVersions, v.Version)
				}
			}
		}
		Expect(providerVersions).ToNot(ContainElement(staleClean))

		Expect(k8sClient.Delete(ctx, mcp)).To(Succeed())
	})

	It("does not update Kubernetes versions when KubernetesVersionUpdateConfig is not defined", func(ctx SpecContext) {
		var mcp v1alpha1.ManagedCloudProfile
		mcp.Name = "test-no-k8s-update"
		mcp.Spec.CloudProfile = baseCloudProfileSpec(validMachineImage("bar", "0.3.0"))
		// No KubernetesVersionUpdateConfig set.
		Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())

		expectReconcileStatus(ctx, &mcp, v1alpha1.SucceededReconcileStatus)

		cp := getCloudProfile(ctx, mcp.Name)

		// The versions must be exactly what the MCP spec declared: the updater
		// never ran, so no source-provided versions were added.
		var versions []string
		for _, v := range cp.Spec.Kubernetes.Versions {
			versions = append(versions, v.Version)
		}
		Expect(versions).To(ConsistOf("1.30.0"))

		Expect(k8sClient.Delete(ctx, &mcp)).To(Succeed())
		Expect(k8sClient.Delete(ctx, cp)).To(Succeed())
	})

	It("does not update machine images when MachineImageUpdates is empty", func(ctx SpecContext) {
		var mcp v1alpha1.ManagedCloudProfile
		mcp.Name = "test-no-image-update"
		mcp.Spec.CloudProfile = baseCloudProfileSpec(validMachineImage("static-image", "1.0.0"))
		// No MachineImageUpdates set.
		Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())

		expectReconcileStatus(ctx, &mcp, v1alpha1.SucceededReconcileStatus)

		cp := getCloudProfile(ctx, mcp.Name)

		// Machine images must be exactly what the MCP spec declared: no updater ran.
		Expect(cp.Spec.MachineImages).To(HaveLen(1))
		Expect(cp.Spec.MachineImages[0].Name).To(Equal("static-image"))
		Expect(versionsByMachineImage(cp, "static-image")).To(ConsistOf("1.0.0"))

		Expect(k8sClient.Delete(ctx, &mcp)).To(Succeed())
		Expect(k8sClient.Delete(ctx, cp)).To(Succeed())
	})

	It("reports failure when MinVersionForUpdate is not valid semver", func(ctx SpecContext) {
		var mcp v1alpha1.ManagedCloudProfile
		mcp.Name = "test-invalid-min-version"
		mcp.Spec.CloudProfile = baseCloudProfileSpec()
		mcp.Spec.MachineImageUpdates = []v1alpha1.MachineImageUpdate{
			{
				ImageName:           "some-image",
				MinVersionForUpdate: new("not-semver"),
				Enrichment:          keppelEnrichment(orasRepoName("repo")),
				Source: v1alpha1.MachineImageUpdateSource{
					OCI: &v1alpha1.OCI{
						Registry:   registryAddr,
						Repository: orasRepoName("repo"),
						Insecure:   true,
					},
				},
				Provider: v1alpha1.MachineImageUpdateProvider{
					IroncoreMetal: &v1alpha1.MachineImagesUpdateProviderIroncoreMetal{
						Registry:   registryAddr,
						Repository: orasRepoName("repo"),
					},
				},
			},
		}
		Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())

		expectReconcileStatus(ctx, &mcp, v1alpha1.FailedReconcileStatus)
		expectAppliedCondition(&mcp, metav1.ConditionFalse,
			HaveField("Reason", "ApplyFailed"),
			HaveField("Message", ContainSubstring("not valid semver")),
		)

		Expect(k8sClient.Delete(ctx, &mcp)).To(Succeed())
	})

	It("reports failure when no machine image source is configured", func(ctx SpecContext) {
		var mcp v1alpha1.ManagedCloudProfile
		mcp.Name = "test-no-source"
		mcp.Spec.CloudProfile = baseCloudProfileSpec()
		mcp.Spec.MachineImageUpdates = []v1alpha1.MachineImageUpdate{
			{
				ImageName: "some-image",
				// Source intentionally empty — no OCI, no Glance.
				Provider: v1alpha1.MachineImageUpdateProvider{
					IroncoreMetal: &v1alpha1.MachineImagesUpdateProviderIroncoreMetal{
						Registry:   registryAddr,
						Repository: orasRepoName("repo"),
					},
				},
			},
		}
		Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())

		expectReconcileStatus(ctx, &mcp, v1alpha1.FailedReconcileStatus)
		expectAppliedCondition(&mcp, metav1.ConditionFalse,
			HaveField("Reason", "ApplyFailed"),
			HaveField("Message", ContainSubstring("no machine images source configured")),
		)

		Expect(k8sClient.Delete(ctx, &mcp)).To(Succeed())
	})

	It("reports failure when no machine image provider is configured", func(ctx SpecContext) {
		var mcp v1alpha1.ManagedCloudProfile
		mcp.Name = "test-no-provider"
		mcp.Spec.CloudProfile = baseCloudProfileSpec()
		mcp.Spec.MachineImageUpdates = []v1alpha1.MachineImageUpdate{
			{
				ImageName:  "some-image",
				Enrichment: keppelEnrichment(orasRepoName("repo")),
				Source: v1alpha1.MachineImageUpdateSource{
					OCI: &v1alpha1.OCI{
						Registry:   registryAddr,
						Repository: orasRepoName("repo"),
						Insecure:   true,
					},
				},
				// Provider intentionally empty — no IroncoreMetal, no OpenStack.
			},
		}
		Expect(k8sClient.Create(ctx, &mcp)).To(Succeed())

		expectReconcileStatus(ctx, &mcp, v1alpha1.FailedReconcileStatus)
		expectAppliedCondition(&mcp, metav1.ConditionFalse,
			HaveField("Reason", "ApplyFailed"),
			HaveField("Message", ContainSubstring("no known provider configured")),
		)

		Expect(k8sClient.Delete(ctx, &mcp)).To(Succeed())
	})

})

var _ = DescribeTable("ValidateMinVersionForUpdate",
	func(input string, expectErr bool) {
		err := controllers.ValidateMinVersionForUpdate(input)
		if expectErr {
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("not valid semver"))
		} else {
			Expect(err).NotTo(HaveOccurred())
		}
	},
	Entry("valid three-part semver", "1877.0.0", false),
	Entry("valid minimal semver", "1.2.3", false),
	Entry("pre-release semver", "1.0.0-rc.1", false),
	Entry("missing patch component", "1877.0", true),
	Entry("non-numeric string", "not-semver", true),
	Entry("empty string", "", true),
)
