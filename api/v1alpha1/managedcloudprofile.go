// SPDX-FileCopyrightText: 2025 SAP SE or an SAP affiliate company
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"time"

	gardenerv1beta1 "github.com/gardener/gardener/pkg/apis/core/v1beta1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	runtime "k8s.io/apimachinery/pkg/runtime"
)

type ManagedCloudProfileSpec struct {
	// CloudProfile contains the base spec of the CloudProfile.
	CloudProfile CloudProfileSpec `json:"cloudProfile"`

	// MachineImagesPaused disables automatic machine image updates and keeps the
	// existing CloudProfile machine images and provider config unchanged. Other
	// updates (e.g. Kubernetes versions and base spec fields) still apply.
	// +optional
	MachineImagesPaused bool `json:"machineImagesPaused,omitempty"`

	// MachineImageUpdates contains the source and provider information to automate machine images.
	// +optional
	MachineImageUpdates []MachineImageUpdate `json:"machineImageUpdates,omitempty"`

	// GarbageCollection contains configuration for automated garbage collection
	// +optional
	GarbageCollection *GarbageCollectionConfig `json:"garbageCollection,omitempty"`

	// KubernetesUpdate contains the source and provider information to automate Kubernetes version updates.
	// +optional
	KubernetesUpdate *KubernetesVersionUpdateConfig `json:"kubernetesUpdate,omitempty"`
}

// Copy the cloud profile spec to override some validation

type CloudProfileSpec struct {
	// CABundle is a certificate bundle which will be installed onto every host machine of shoot cluster targeting this profile.
	// +optional
	CABundle *string `json:"caBundle,omitempty"`
	// Kubernetes contains constraints regarding allowed values of the 'kubernetes' block in the Shoot specification.
	Kubernetes gardenerv1beta1.KubernetesSettings `json:"kubernetes"`
	// MachineImages contains constraints regarding allowed values for machine images in the Shoot specification.
	// +patchMergeKey=name
	// +patchStrategy=merge
	// +optional
	MachineImages []gardenerv1beta1.MachineImage `json:"machineImages" patchStrategy:"merge" patchMergeKey:"name"`
	// MachineTypes contains constraints regarding allowed values for machine types in the 'workers' block in the Shoot specification.
	// +patchMergeKey=name
	// +patchStrategy=merge
	// +optional
	MachineTypes []gardenerv1beta1.MachineType `json:"machineTypes" patchStrategy:"merge" patchMergeKey:"name"`
	// ProviderConfig contains provider-specific configuration for the profile.
	// +optional
	ProviderConfig *runtime.RawExtension `json:"providerConfig,omitempty"`
	// Regions contains constraints regarding allowed values for regions and zones.
	// +patchMergeKey=name
	// +patchStrategy=merge
	// +optional
	Regions []gardenerv1beta1.Region `json:"regions" patchStrategy:"merge" patchMergeKey:"name"`
	// SeedSelector contains an optional list of labels on `Seed` resources that marks those seeds whose shoots may use this provider profile.
	// An empty list means that all seeds of the same provider type are supported.
	// This is useful for environments that are of the same type (like openstack) but may have different "instances"/landscapes.
	// Optionally a list of possible providers can be added to enable cross-provider scheduling. By default, the provider
	// type of the seed must match the shoot's provider.
	// +optional
	SeedSelector *gardenerv1beta1.SeedSelector `json:"seedSelector,omitempty"`
	// Type is the name of the provider.
	Type string `json:"type"`
	// VolumeTypes contains constraints regarding allowed values for volume types in the 'workers' block in the Shoot specification.
	// +patchMergeKey=name
	// +patchStrategy=merge
	// +optional
	VolumeTypes []gardenerv1beta1.VolumeType `json:"volumeTypes,omitempty" patchStrategy:"merge" patchMergeKey:"name"`
	// Bastion contains the machine and image properties
	// +optional
	Bastion *gardenerv1beta1.Bastion `json:"bastion,omitempty"`
	// Limits configures operational limits for Shoot clusters using this CloudProfile.
	// See https://github.com/gardener/gardener/blob/master/docs/usage/shoot/shoot_limits.md.
	// +optional
	Limits *gardenerv1beta1.Limits `json:"limits,omitempty"`
	// MachineCapabilities contains the definition of all possible capabilities in the CloudProfile.
	// Only capabilities and values defined here can be used to describe MachineImages and MachineTypes.
	// The order of values for a given capability is relevant. The most important value is listed first.
	// During maintenance upgrades, the image that matches most capabilities will be selected.
	// +optional
	MachineCapabilities []gardenerv1beta1.CapabilityDefinition `json:"machineCapabilities,omitempty"`
	// ControlPlane holds settings that control what control-plane-related features shoots
	// using this CloudProfile may configure.
	// +optional
	ControlPlane *gardenerv1beta1.CloudProfileControlPlane `json:"controlPlane,omitempty"`
}

type SecretReference struct {
	// Name of a Secret.
	Name string `json:"name"`

	// Namespace of a Secret.
	Namespace string `json:"namespace"`

	// Key within the Secret to use for required data.
	Key string `json:"key"`
}

// +kubebuilder:validation:XValidation:rule="!has(self.source.oci) || (has(self.enrichment) && size(self.enrichment) > 0)",message="an OCI source needs at least one enrichment: it supplies the publish time of the images"
type MachineImageUpdate struct {
	// Source contains configuration for a source for machine images.
	Source MachineImageUpdateSource `json:"source"`

	// Enrichment lists where additional data about each image, such as its
	// publish time, comes from. The entries are asked in order and the first one
	// that knows an image decides. An OCI source needs at least one entry; a
	// Glance source dates its images itself.
	// +kubebuilder:validation:MaxItems=8
	// +optional
	Enrichment []EnrichmentConfig `json:"enrichment,omitempty"`

	// Provider contains configuration for a provider for machine images.
	Provider MachineImageUpdateProvider `json:"provider"`

	// ImageName is the name of the image to maintain automatically
	ImageName string `json:"imageName"`

	// MinVersionForUpdate specifies the minimum image version from which an
	// in-place update to this version can be performed. When set, Gardener
	// admission permits in-place OS updates on existing worker pools.
	// +optional
	MinVersionForUpdate *string `json:"minVersionForUpdate,omitempty"`

	// UpdateStrategy is the update strategy to use for the machine image.
	// Possible values are patch, minor, or major (default).
	// When set, it overrides the updateStrategy defined in spec.cloudProfile.machineImages
	// for this image. This is useful when the image is not listed in spec.cloudProfile.machineImages.
	// +optional
	UpdateStrategy *gardenerv1beta1.MachineImageUpdateStrategy `json:"updateStrategy,omitempty"`

	// Config restricts and adjusts which source versions are written into the
	// CloudProfile for this image (blocklist / allowlist).
	// +optional
	Config *MachineImageConfig `json:"config,omitempty"`
}

// MachineImageConfig controls which source versions are admitted into the
// CloudProfile for a single machine image update, and how the admitted
// versions are classified (see ClassificationConfig).
//
// A version is excluded when it appears in BlockedVersions, or when
// AllowedVersionPatterns is non-empty and the version matches none of the
// patterns. An excluded version that is still referenced by a Shoot is kept but
// force-set to Deprecated with expirationDate=now (so Gardener force-migrates
// the Shoots at their next maintenance window); an excluded version that is not
// referenced is removed entirely.
type MachineImageConfig struct {
	// BlockedVersions lists exact semantic versions excluded from the CloudProfile
	// (e.g. "2150.10.0"). Matching is exact against both the full registry tag
	// and the semantic version.
	// +optional
	// +kubebuilder:validation:items:Pattern=`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?([+_][0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`
	BlockedVersions []string `json:"blockedVersions,omitempty"`

	// AllowedVersionPatterns, when non-empty, admits only versions that satisfy
	// at least one entry (OR).
	//
	// An entry is one or more terms separated by single spaces, and a version
	// must match every term of an entry (AND). For example ">=2150.14.0 2150.*"
	// admits 2150.x from 2150.14.0 on, ">=2150.14.0 <2200.0.0" admits everything
	// from 2150.14.0 up to, but not including, 2200.0.0, and the list
	// ["2150.*", "2262.*"] admits either major.
	//
	// A term is either a glob or a bound.
	//
	// A glob (e.g. "2150.*") is matched per semantic version component, where "*"
	// matches any value at that level. It has one to three dot-separated
	// components, each either "*" or a non-negative integer (e.g. "2150",
	// "2150.*", "2150.1.0"). Omitted trailing components default to "*".
	//
	// A bound is ">=" (inclusive lower bound) or "<" (exclusive upper bound)
	// followed by a complete major.minor.patch version, e.g. ">=2150.14.0" or
	// "<2200.0.0". Wildcards and omitted components are not allowed in a bound,
	// and ">=" and "<" are the only supported operators. Prerelease and build
	// metadata are ignored when comparing.
	//
	// Components are limited to nine digits. An empty list allows all versions.
	// +optional
	// +kubebuilder:validation:items:Pattern=`^((\*|0|[1-9][0-9]{0,8})(\.(\*|0|[1-9][0-9]{0,8})){0,2}|(>=|<)(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8}))( ((\*|0|[1-9][0-9]{0,8})(\.(\*|0|[1-9][0-9]{0,8})){0,2}|(>=|<)(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})))*$`
	AllowedVersionPatterns []string `json:"allowedVersionPatterns,omitempty"`

	// Classification tunes how source versions are staged and classified.
	// +optional
	Classification *ClassificationConfig `json:"classification,omitempty"`
}

// ClassificationConfig controls the staging and lifecycle classification of
// source versions for a single machine image.
type ClassificationConfig struct {
	// StabilizationPeriod is the minimum time a version must have existed in the
	// source registry before it enters the CloudProfile. Age is measured from the
	// version's publish time (registry push timestamp). Versions that are younger
	// are withheld; versions already referenced by a Shoot are never withheld.
	// A version without a known publish time is withheld while this is set.
	// Unset or zero disables the delay.
	// +optional
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('0s')",message="stabilizationPeriod must not be negative"
	StabilizationPeriod *metav1.Duration `json:"stabilizationPeriod,omitempty"`

	// MaxSupportedAge is how long a version stays usable after it entered the
	// CloudProfile. The expirationDate of every version is
	// publishTime + stabilizationPeriod + maxSupportedAge, so it is the same on
	// every reconcile. Once it has passed, the version is removed from the
	// CloudProfile unless a Shoot still references it; a referenced version is kept
	// as deprecated with that (past) date, so Gardener treats it as expired and
	// force-migrates the Shoots at their next maintenance window.
	// Unset defaults to 4320h (6 months).
	// +optional
	// +kubebuilder:validation:XValidation:rule="duration(self) > duration('0s')",message="maxSupportedAge must be positive"
	MaxSupportedAge *metav1.Duration `json:"maxSupportedAge,omitempty"`
}

// DefaultMaxSupportedAge is the MaxSupportedAge used when none is configured
// (6 months).
const DefaultMaxSupportedAge = 4320 * time.Hour

// ImageFilter defines admission criteria for source images.
type ImageFilter struct {
	// RequiredFeatureSetValues lists exact values that must all be present in the
	// image's feature_set OCI annotation (e.g. "_usi", "scibase"). Images missing
	// any of these values are excluded from the CloudProfile entirely.
	// +optional
	RequiredFeatureSetValues []string `json:"requiredFeatureSetValues,omitempty"`
}

type GarbageCollectionConfig struct {
	// Enabled toggles garbage collection for this image.
	// +optional
	Enabled bool `json:"enabled,omitempty"`
	// MaxAge defines the maximum age for images to keep. Images older than
	// now - MaxAge are eligible for deletion.
	// +optional
	// +kubebuilder:validation:XValidation:rule="duration(self) >= duration('0s')",message="maxAge must not be negative"
	MaxAge metav1.Duration `json:"maxAge,omitempty"`
}

type KubernetesVersionUpdateConfig struct {
	// ExpirationThreshold defines the grace period after a version's expiration date.
	// Versions whose expiration date has passed by more than this duration will be
	// removed from the CloudProfile.
	ExpirationThreshold metav1.Duration `json:"expirationThreshold,omitempty"`

	// LandscapeSetup contains the OCI source configuration for Kubernetes versions.
	// +optional
	LandscapeSetup *LandscapeSetup `json:"landscapeSetup,omitempty"`
}

// LandscapeSetup configures the OCI component-descriptor source for Kubernetes versions.
type LandscapeSetup struct {
	// OCI contains configuration for the OCI component-descriptor source.
	OCI OCI `json:"oci"`
	// Provider is the provider name to select from the kubernetes-version-data blob,
	Provider string `json:"provider"`
}

type MachineImageUpdateSource struct {
	// OCI contains configuration for an OCI source.
	// +optional
	OCI *OCI `json:"oci,omitempty"`
	// Glance contains configuration for an OpenStack Glance source.
	// +optional
	Glance *GlanceSource `json:"glance,omitempty"`
}

// GlanceSource configures discovery of gardenlinux images from OpenStack Glance.
type GlanceSource struct {
	// AuthURLFormat is the Keystone endpoint format string with a single "%s" for the region.
	AuthURLFormat string `json:"authURLFormat"`
	// Regions is the list of OpenStack regions to query.
	Regions []string `json:"regions"`
	// NamePrefix selects images by name prefix. Empty means the default.
	// +optional
	NamePrefix string `json:"namePrefix,omitempty"`
	// KeepLatest limits results to the newest N versions.
	// +optional
	KeepLatest int `json:"keepLatest,omitempty"`
	// VersionOffset controls how many newest GardenLinux versions to skip before applying KeepLatest.
	// +optional
	VersionOffset int `json:"versionOffset,omitempty"`
	// ExcludedSuffixes is the list of version suffixes to skip when selecting images
	// +optional
	ExcludedSuffixes []string `json:"excludedSuffixes,omitempty"`
	// RequireAllRegions, when true, keeps only versions that are present in every
	// region that was successfully queried. Versions missing from some regions are dropped.
	// +optional
	RequireAllRegions bool `json:"requireAllRegions,omitempty"`
	// Parallel bounds how many regions are queried concurrently.
	// +optional
	Parallel int64 `json:"parallel,omitempty"`
	// ProjectName scopes the token.
	ProjectName string `json:"projectName"`
	// ProjectDomainName scopes the token domain.
	ProjectDomainName string `json:"projectDomainName"`
	// Username for authentication.
	Username string `json:"username"`
	// UserDomainName is the domain of the authenticating user.
	UserDomainName string `json:"userDomainName"`
	// PasswordSecret is a reference to a secret containing the OpenStack password.
	PasswordSecret SecretReference `json:"passwordSecret"`
}

type OCI struct {
	// Registry contains the hostname and port of the OCI registry
	Registry string `json:"registry"`
	// Repository contains the monitored repository
	Repository string `json:"repository"`
	// Username for authentication
	// +optional
	Username string `json:"username,omitempty"`
	// Password for authentication
	// +optional
	Password SecretReference `json:"password,omitempty"`
	// Insecure disables TLS
	// +optional
	Insecure bool `json:"insecure,omitempty"`
	// ImageFilter defines criteria for filtering source images before they are
	// written into the CloudProfile. Only applies when this OCI source is used
	// for machine image updates (not for Kubernetes version sources).
	// +optional
	ImageFilter *ImageFilter `json:"imageFilter,omitempty"`
	// FeatureToCapabilityMap maps raw feature_set annotation values (e.g. "_usidev")
	// to boolean CloudProfile capability names (e.g. "usidev"). For each entry,
	// presence of the key in the annotation produces CapabilityName: [true],
	// absence produces CapabilityName: [false].
	// +optional
	FeatureToCapabilityMap map[string]string `json:"featureToCapabilityMap,omitempty"`
}

// EnrichmentConfig is one provider of additional data about the images of a
// machine image update, such as the publish time. It is named by the block that
// is set.
// +kubebuilder:validation:XValidation:rule="has(self.keppel)",message="an enrichment needs a provider: keppel"
type EnrichmentConfig struct {
	// Keppel reads push times from the Keppel API.
	// +optional
	Keppel *KeppelEnrichment `json:"keppel,omitempty"`
}

// KeppelEnrichment configures reading push times from the Keppel API.
type KeppelEnrichment struct {
	// APIHost is the hostname[:port] serving the Keppel API. Name a regional host
	// that holds the full copy: replicas report later push times and a global
	// host may not serve the API.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?(:[0-9]{1,5})?$`
	APIHost string `json:"apiHost"`

	// Repository is the repository whose push times are read, as
	// <account>/<repository-path>.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:Pattern=`^[^/]+/.+$`
	Repository string `json:"repository"`

	// Insecure speaks plain HTTP to the Keppel API.
	// +optional
	Insecure bool `json:"insecure,omitempty"`
}

type MachineImageUpdateProvider struct {
	// Ironcore contains configuration to update provider.machineImages for ironcore-metal CloudProfiles
	// +optional
	IroncoreMetal *MachineImagesUpdateProviderIroncoreMetal `json:"ironcoreMetal,omitempty"`
	// OpenStack contains configuration to update provider.machineImages for OpenStack CloudProfiles.
	// +optional
	OpenStack *MachineImagesUpdateProviderOpenStack `json:"openStack,omitempty"`
}

type MachineImagesUpdateProviderOpenStack struct{}

type MachineImagesUpdateProviderIroncoreMetal struct {
	// Registry contains the hostname and port of the OCI registry
	Registry string `json:"registry"`
	// Repository contains the repository containing images
	Repository string `json:"repository"`
}

type ReconcileStatus string

const (
	SucceededReconcileStatus ReconcileStatus = "Succeeded"
	FailedReconcileStatus    ReconcileStatus = "Failed"
)

type ManagedCloudProfileStatus struct {
	// Summarized status of the ManagedCloudProfile
	// +optional
	Status ReconcileStatus `json:"status"`

	// Conditions represents the latest available observations of the server's current state.
	// +patchStrategy=merge
	// +patchMergeKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty" patchStrategy:"merge" patchMergeKey:"type" protobuf:"bytes,1,rep,name=conditions"`
}

//+kubebuilder:object:root=true
//+kubebuilder:subresource:status
//+kubebuilder:resource:path=managedcloudprofiles
//+kubebuilder:resource:singular=managedcloudprofile
//+kubebuilder:resource:scope=Cluster
//+kubebuilder:printcolumn:name="Status",type=string,JSONPath=`.status.status`

// ManagedCloudProfile is the Schema for the ManagedCloudProfile API.
type ManagedCloudProfile struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ManagedCloudProfileSpec   `json:"spec,omitempty"`
	Status ManagedCloudProfileStatus `json:"status,omitempty"`
}

//+kubebuilder:object:root=true

// ManagedCloudProfileList contains a list of ManagedCloudProfiles.
type ManagedCloudProfileList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ManagedCloudProfile `json:"items"`
}
