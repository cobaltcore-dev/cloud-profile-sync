// SPDX-FileCopyrightText: 2025 SAP SE or an SAP affiliate company
// SPDX-License-Identifier: Apache-2.0

package glance

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"github.com/gophercloud/gophercloud/v2"
	"github.com/gophercloud/gophercloud/v2/openstack/image/v2/images"

	"github.com/cobaltcore-dev/cloud-profile-sync/cloudprofilesync/ossync"
)

const (
	testRegion  = "region-1"
	testVersion = "2150.8.0"
	// stdImage and usiImage are the standard and _usi variants of the same version.
	stdImage = "gardenlinux-openstack-gardener_prod-amd64-2150.8.0-40f62d58"
	usiImage = "gardenlinux-openstack-gardener_prod_usi-amd64-2150.8.0-40f62d58"
)

func TestParseVersionSkipsUsiVariant(t *testing.T) {
	g := newTestGlance(t, GlanceParams{Regions: []string{testRegion}}, nil)

	tests := []struct {
		name     string
		imgName  string
		wantVer  string
		wantKeep bool
	}{
		{
			name:     "standard image is parsed",
			imgName:  stdImage,
			wantVer:  testVersion,
			wantKeep: true,
		},
		{
			name:     "usi variant passes without SkipVersions configured",
			imgName:  usiImage,
			wantKeep: false, // prefix mismatch: _usi prefix differs from defaultGlanceNamePrefix
		},
		{
			name:     "unrelated image is skipped",
			imgName:  "some-other-image-1.2.3-deadbeef",
			wantKeep: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, keep := g.parseVersion(tc.imgName)
			if keep != tc.wantKeep {
				t.Fatalf("parseVersion(%q) keep = %v, want %v", tc.imgName, keep, tc.wantKeep)
			}
			if keep && got != tc.wantVer {
				t.Errorf("parseVersion(%q) = %q, want %q", tc.imgName, got, tc.wantVer)
			}
		})
	}
}

func TestParseVersionSkipVersions(t *testing.T) {
	g := newTestGlance(t, GlanceParams{
		Regions:          []string{testRegion},
		ExcludedSuffixes: []string{"_usi", "-test"},
	}, nil)

	tests := []struct {
		name     string
		imgName  string
		wantVer  string
		wantKeep bool
	}{
		{
			name:     "standard image is parsed",
			imgName:  stdImage,
			wantVer:  testVersion,
			wantKeep: true,
		},
		{
			name:     "usi variant is skipped via SkipVersions",
			imgName:  usiImage,
			wantKeep: false,
		},
		{
			name:     "usi variant with two-part version is skipped",
			imgName:  "gardenlinux-openstack-gardener_prod_usi-amd64-1877.13-81e502e7",
			wantKeep: false,
		},
		{
			name:     "test variant is skipped via SkipVersions",
			imgName:  "gardenlinux-openstack-gardener_prod-test-amd64-1877.13-81e502e7",
			wantKeep: false,
		},
		{
			name:     "unrelated image is skipped",
			imgName:  "some-other-image-1.2.3-deadbeef",
			wantKeep: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, keep := g.parseVersion(tc.imgName)
			if keep != tc.wantKeep {
				t.Fatalf("parseVersion(%q) keep = %v, want %v", tc.imgName, keep, tc.wantKeep)
			}
			if keep && got != tc.wantVer {
				t.Errorf("parseVersion(%q) = %q, want %q", tc.imgName, got, tc.wantVer)
			}
		})
	}
}

// When a version has both a standard and a usi image, only the standard one survives.
func TestGetVersionsUsiDoesNotCollide(t *testing.T) {
	imgs := []images.Image{
		{ID: "standard-uuid", Name: stdImage},
		{ID: "usi-uuid", Name: usiImage},
	}
	g := newTestGlance(t, GlanceParams{Regions: []string{testRegion}, ExcludedSuffixes: []string{"_usi"}}, map[string][]images.Image{testRegion: imgs})

	versions, err := g.GetVersions(context.Background())
	if err != nil {
		t.Fatalf("GetVersions: %v", err)
	}
	if len(versions) != 1 {
		t.Fatalf("got %d versions, want 1 (usi must not create a second entry): %+v", len(versions), versions)
	}
	v := versions[0]
	if v.Version != testVersion {
		t.Errorf("version = %q, want %s", v.Version, testVersion)
	}
	if len(v.Regions) != 1 {
		t.Fatalf("got %d region entries, want 1 (usi must not duplicate the region)", len(v.Regions))
	}
	if v.Regions[0].ID != "standard-uuid" {
		t.Errorf("region ID = %q, want standard-uuid (usi UUID must not win)", v.Regions[0].ID)
	}
}

// When a region has two images for the same version (a rebuilt image with a new
// UUID), the newest active image is chosen deterministically.
func TestGetVersionsPicksCanonicalImage(t *testing.T) {
	older := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	newer := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	imgs := []images.Image{
		{ID: "old-active", Name: stdImage, Status: images.ImageStatusActive, CreatedAt: older},
		{ID: "new-active", Name: stdImage, Status: images.ImageStatusActive, CreatedAt: newer},
		{ID: "new-queued", Name: stdImage, Status: images.ImageStatusQueued, CreatedAt: newer},
	}
	g := newTestGlance(t, GlanceParams{Regions: []string{testRegion}}, map[string][]images.Image{testRegion: imgs})

	versions, err := g.GetVersions(context.Background())
	if err != nil {
		t.Fatalf("GetVersions: %v", err)
	}
	if len(versions) != 1 {
		t.Fatalf("got %d versions, want 1: %+v", len(versions), versions)
	}
	v := versions[0]
	if len(v.Regions) != 1 {
		t.Fatalf("got %d region entries, want 1 (rebuilt image must not duplicate the region): %+v", len(v.Regions), v.Regions)
	}
	if v.Regions[0].ID != "new-active" {
		t.Errorf("region ID = %q, want new-active (newest active image must win)", v.Regions[0].ID)
	}
}

// preferImage selection is stable regardless of listing order.
func TestPreferImageDeterministic(t *testing.T) {
	base := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	active := images.Image{ID: "a", Status: images.ImageStatusActive, CreatedAt: base}
	queued := images.Image{ID: "z", Status: images.ImageStatusQueued, CreatedAt: base.Add(time.Hour)}
	if !preferImage(active, queued) {
		t.Error("active image should be preferred over a newer queued image")
	}
	if preferImage(queued, active) {
		t.Error("newer queued image should not be preferred over an active image")
	}

	// Same status and CreatedAt: larger UUID wins, both directions.
	lo := images.Image{ID: "aaa", Status: images.ImageStatusActive, CreatedAt: base}
	hi := images.Image{ID: "bbb", Status: images.ImageStatusActive, CreatedAt: base}
	if !preferImage(hi, lo) || preferImage(lo, hi) {
		t.Error("UUID tie-break is not deterministic")
	}
}

// The oldest version is marked deprecated and gets an expiration date stamped;
// newer (supported) versions have none.
func TestGetVersionsStampsExpirationOnDeprecated(t *testing.T) {
	imgs := []images.Image{
		{ID: "old-uuid", Name: "gardenlinux-openstack-gardener_prod-amd64-2150.8.0-40f62d58"},
		{ID: "new-uuid", Name: "gardenlinux-openstack-gardener_prod-amd64-2151.0.0-50f62d58"},
	}
	g := newTestGlance(t, GlanceParams{Regions: []string{testRegion}}, map[string][]images.Image{testRegion: imgs})

	versions, err := g.GetVersions(context.Background())
	if err != nil {
		t.Fatalf("GetVersions: %v", err)
	}
	if len(versions) != 2 {
		t.Fatalf("got %d versions, want 2: %+v", len(versions), versions)
	}
	// versions is sorted newest-first, so the last entry is the deprecated one.
	newest, oldest := versions[0], versions[len(versions)-1]
	if oldest.ExpirationDate == nil {
		t.Error("deprecated version should have an expiration date stamped")
	}
	if newest.ExpirationDate != nil {
		t.Errorf("supported version should not have an expiration date, got %v", newest.ExpirationDate)
	}
}

// imageName builds a standard gardenlinux Glance image name for a version.
func imageName(version string) string {
	return defaultGlanceNamePrefix + version + "-deadbeef"
}

// versionStrings extracts the ordered version strings from the result.
func versionStrings(vs []ossync.SourceImage) []string {
	out := make([]string, len(vs))
	for i, v := range vs {
		out[i] = v.Version
	}
	return out
}

// VersionOffset selects a slice of the newest-first versions, skipping the first
// `offset` and keeping the next `keepLatest`.
func TestGetVersionsVersionOffset(t *testing.T) {
	// Five versions; GetVersions sorts them newest-first: 5,4,3,2,1.
	allVersions := []string{"1.0.0", "2.0.0", "3.0.0", "4.0.0", "5.0.0"}
	imgs := make([]images.Image, 0, len(allVersions))
	for _, v := range allVersions {
		imgs = append(imgs, images.Image{ID: v + "-uuid", Name: imageName(v)})
	}

	tests := []struct {
		name       string
		keepLatest int
		offset     int
		want       []string
	}{
		{
			name:       "offset 0 keeps newest N",
			keepLatest: 3,
			offset:     0,
			want:       []string{"5.0.0", "4.0.0", "3.0.0"},
		},
		{
			name:       "offset skips the newest versions",
			keepLatest: 2,
			offset:     2,
			want:       []string{"3.0.0", "2.0.0"},
		},
		{
			name:       "offset reaches the oldest window",
			keepLatest: 2,
			offset:     3,
			want:       []string{"2.0.0", "1.0.0"},
		},
		{
			name:       "offset applies even when keepLatest covers all versions",
			keepLatest: 5,
			offset:     2,
			want:       []string{"3.0.0", "2.0.0", "1.0.0"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			g := newTestGlance(t, GlanceParams{
				Regions:       []string{testRegion},
				KeepLatest:    tc.keepLatest,
				VersionOffset: tc.offset,
			}, map[string][]images.Image{testRegion: imgs})

			versions, err := g.GetVersions(context.Background())
			if err != nil {
				t.Fatalf("GetVersions: %v", err)
			}
			got := versionStrings(versions)
			if !slices.Equal(got, tc.want) {
				t.Errorf("versions = %v, want %v", got, tc.want)
			}
		})
	}
}

// A VersionOffset whose window runs past the available versions must not panic
// and must not slice out of bounds.
func TestGetVersionsVersionOffsetOutOfBounds(t *testing.T) {
	allVersions := []string{"1.0.0", "2.0.0", "3.0.0", "4.0.0"}
	imgs := make([]images.Image, 0, len(allVersions))
	for _, v := range allVersions {
		imgs = append(imgs, images.Image{ID: v + "-uuid", Name: imageName(v)})
	}

	// len=4, keepLatest=3 satisfies the len>keepLatest guard, but offset=2 makes
	// the upper bound offset+keepLatest = 5, which is past len(versions).
	g := newTestGlance(t, GlanceParams{
		Regions:       []string{testRegion},
		KeepLatest:    3,
		VersionOffset: 2,
	}, map[string][]images.Image{testRegion: imgs})

	versions, err := g.GetVersions(context.Background())
	if err != nil {
		t.Fatalf("GetVersions: %v", err)
	}
	// Expect the window to be clamped to the available versions. Versions sorted
	// newest-first are 4,3,2,1; skipping the 2 newest leaves 2.0.0, 1.0.0. The
	// upper bound must clamp instead of panicking.
	got := versionStrings(versions)
	want := []string{"2.0.0", "1.0.0"}
	if !slices.Equal(got, want) {
		t.Errorf("versions = %v, want %v (window must clamp to available range)", got, want)
	}
}

// testCreatedAt is the creation time newTestGlance gives fixture images that
// have none: the source skips images without one, which most specs do not care about.
var testCreatedAt = time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)

// newTestGlance is newRawTestGlance with a default CreatedAt on every image lacking one.
func newTestGlance(t *testing.T, params GlanceParams, imgsByRegion map[string][]images.Image) *Glance {
	t.Helper()
	stamped := make(map[string][]images.Image, len(imgsByRegion))
	for region, imgs := range imgsByRegion {
		out := make([]images.Image, len(imgs))
		for i, img := range imgs {
			if img.CreatedAt.IsZero() {
				img.CreatedAt = testCreatedAt
			}
			out[i] = img
		}
		stamped[region] = out
	}
	return newRawTestGlance(t, params, stamped)
}

// newRawTestGlance builds a Glance source with auth/list stubbed so no real OpenStack
// is contacted. Images are served exactly as given.
func newRawTestGlance(t *testing.T, params GlanceParams, imgsByRegion map[string][]images.Image) *Glance {
	t.Helper()
	if params.AuthURLFormat == "" {
		params.AuthURLFormat = "https://keystone.%s.example.com/v3"
	}
	g, err := NewGlance(params, logr.Discard())
	if err != nil {
		t.Fatalf("NewGlance: %v", err)
	}
	g.authenticate = func(ctx context.Context, authURL string, opts gophercloud.AuthOptions) (*gophercloud.ProviderClient, error) {
		return &gophercloud.ProviderClient{}, nil
	}
	g.listImages = func(ctx context.Context, provider *gophercloud.ProviderClient, region string) ([]images.Image, error) {
		return imgsByRegion[region], nil
	}
	return g
}

// GetVersions must set CleanVersion equal to Version for every returned image.
// For Glance, the parsed name already produces a clean semver — no separate annotation exists.
func TestGetVersionsSetsCleanVersion(t *testing.T) {
	imgs := []images.Image{
		{ID: "uuid-1", Name: imageName(testVersion)},
	}
	g := newTestGlance(t, GlanceParams{Regions: []string{testRegion}}, map[string][]images.Image{testRegion: imgs})

	versions, err := g.GetVersions(context.Background())
	if err != nil {
		t.Fatalf("GetVersions: %v", err)
	}
	if len(versions) != 1 {
		t.Fatalf("got %d versions, want 1", len(versions))
	}
	v := versions[0]
	if v.CleanVersion != v.Version {
		t.Errorf("CleanVersion = %q, want it to equal Version %q", v.CleanVersion, v.Version)
	}
	if v.CleanVersion != testVersion {
		t.Errorf("CleanVersion = %q, want %q", v.CleanVersion, testVersion)
	}
}

// GetVersions must populate Capabilities with architecture=amd64 for every returned image.
// The namePrefix already encodes the architecture, so no additional parsing is needed.
func TestGetVersionsSetsArchitectureCapability(t *testing.T) {
	imgs := []images.Image{
		{ID: "uuid-1", Name: imageName(testVersion)},
	}
	g := newTestGlance(t, GlanceParams{Regions: []string{testRegion}}, map[string][]images.Image{testRegion: imgs})

	versions, err := g.GetVersions(context.Background())
	if err != nil {
		t.Fatalf("GetVersions: %v", err)
	}
	if len(versions) != 1 {
		t.Fatalf("got %d versions, want 1", len(versions))
	}
	v := versions[0]
	if v.Capabilities == nil {
		t.Fatal("Capabilities is nil, want {architecture: [amd64]}")
	}
	arch, ok := v.Capabilities["architecture"]
	if !ok {
		t.Fatal("Capabilities missing key \"architecture\"")
	}
	if len(arch) != 1 || arch[0] != "amd64" {
		t.Errorf("Capabilities[architecture] = %v, want [amd64]", arch)
	}
}

// When the same version is discovered in multiple regions, CleanVersion and Capabilities
// must be preserved on the aggregated entry (not lost during the cross-region merge).
func TestGetVersionsMultiRegionPropagatesCapabilities(t *testing.T) {
	const (
		region1 = "region1"
		region2 = "region2"
	)
	imgsByRegion := map[string][]images.Image{
		region1: {{ID: "uuid-de", Name: imageName(testVersion)}},
		region2: {{ID: "uuid-nl", Name: imageName(testVersion)}},
	}
	g := newTestGlance(t, GlanceParams{Regions: []string{region1, region2}}, imgsByRegion)

	versions, err := g.GetVersions(context.Background())
	if err != nil {
		t.Fatalf("GetVersions: %v", err)
	}
	if len(versions) != 1 {
		t.Fatalf("got %d versions, want 1 (same version across two regions must aggregate)", len(versions))
	}
	v := versions[0]
	if v.CleanVersion != testVersion {
		t.Errorf("CleanVersion = %q, want %q after multi-region aggregation", v.CleanVersion, testVersion)
	}
	if v.Capabilities == nil {
		t.Fatal("Capabilities is nil after multi-region aggregation, want {architecture: [amd64]}")
	}
	if len(v.Regions) != 2 {
		t.Errorf("got %d regions, want 2", len(v.Regions))
	}
}

// With RequireAllRegions set, a version present in only some regions must be dropped,
// while a version present in every queried region is kept.
func TestGetVersionsRequireAllRegions(t *testing.T) {
	const (
		region1 = "region1"
		region2 = "region2"
	)
	const (
		everywhere = "2150.11.0"
		oneRegion  = "2380.0.0"
	)
	imgsByRegion := map[string][]images.Image{
		region1: {
			{ID: "uuid-1-all", Name: imageName(everywhere)},
		},
		region2: {
			{ID: "uuid-2-all", Name: imageName(everywhere)},
			{ID: "uuid-2-one", Name: imageName(oneRegion)},
		},
	}
	g := newTestGlance(t, GlanceParams{Regions: []string{region1, region2}, RequireAllRegions: true}, imgsByRegion)

	versions, err := g.GetVersions(context.Background())
	if err != nil {
		t.Fatalf("GetVersions: %v", err)
	}
	if len(versions) != 1 {
		t.Fatalf("got %d versions, want 1 (version in a single region must be dropped): %+v", len(versions), versions)
	}
	if versions[0].Version != everywhere {
		t.Errorf("kept version = %q, want %q", versions[0].Version, everywhere)
	}
}

// Each Glance filter step reports how many versions it removed.
func TestGetVersionsLogsFilterSteps(t *testing.T) {
	imgsByRegion := map[string][]images.Image{
		"region1": {
			{ID: "a1", Name: imageName("1.0.0")},
			{ID: "a2", Name: imageName("2.0.0")},
			{ID: "a3", Name: imageName("3.0.0")},
		},
		"region2": {
			{ID: "b2", Name: imageName("2.0.0")},
			{ID: "b3", Name: imageName("3.0.0")},
		},
	}
	g := newTestGlance(t, GlanceParams{Regions: []string{"region1", "region2"}, RequireAllRegions: true, KeepLatest: 1}, imgsByRegion)
	var logged []string
	g.log = funcr.New(func(prefix, args string) { logged = append(logged, prefix+args) }, funcr.Options{})

	if _, err := g.GetVersions(context.Background()); err != nil {
		t.Fatalf("GetVersions: %v", err)
	}
	out := strings.Join(logged, "\n")
	for _, want := range []string{
		`"msg"="collected Glance versions" "regions"=2 "failedRegions"=0 "versions"=3`,
		`"step"="require-all-regions" "before"=3 "after"=2 "removed"=1 "queriedRegions"=2`,
		`"step"="keep-latest" "before"=2 "after"=1 "removed"=1 "keepLatest"=1 "versionOffset"=0`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %s, got:\n%s", want, out)
		}
	}
}

// RequireAllRegions must use the successfully-queried regions as the baseline, not the
// configured list: a version present in every reachable region is kept even when another
// region failed to be queried.
func TestGetVersionsRequireAllRegionsIgnoresFailedRegions(t *testing.T) {
	const (
		okRegion   = "region-ok"
		failRegion = "region-fail"
	)
	imgsByRegion := map[string][]images.Image{
		okRegion: {{ID: "uuid-ok", Name: imageName(testVersion), CreatedAt: testCreatedAt}},
	}
	g := newTestGlance(t, GlanceParams{Regions: []string{okRegion, failRegion}, RequireAllRegions: true}, imgsByRegion)
	g.listImages = func(ctx context.Context, provider *gophercloud.ProviderClient, region string) ([]images.Image, error) {
		if region == failRegion {
			return nil, errors.New("boom")
		}
		return imgsByRegion[region], nil
	}

	versions, err := g.GetVersions(context.Background())
	if err != nil {
		t.Fatalf("GetVersions: %v", err)
	}
	if len(versions) != 1 {
		t.Fatalf("got %d versions, want 1 (a failed region must not wipe out versions): %+v", len(versions), versions)
	}
}

// PublishedAt is the image creation time; across regions the oldest wins, since
// a version is published as soon as its first regional image exists.
func TestGetVersionsSetsPublishedAt(t *testing.T) {
	const (
		region1 = "region1"
		region2 = "region2"
	)
	early := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	late := time.Date(2025, 1, 3, 0, 0, 0, 0, time.UTC)
	imgsByRegion := map[string][]images.Image{
		region1: {{ID: "uuid-1", Name: imageName(testVersion), CreatedAt: early}},
		region2: {{ID: "uuid-2", Name: imageName(testVersion), CreatedAt: late}},
	}
	g := newTestGlance(t, GlanceParams{Regions: []string{region1, region2}}, imgsByRegion)

	versions, err := g.GetVersions(context.Background())
	if err != nil {
		t.Fatalf("GetVersions: %v", err)
	}
	if len(versions) != 1 {
		t.Fatalf("got %d versions, want 1", len(versions))
	}
	if !versions[0].PublishedAt.Equal(early) {
		t.Errorf("PublishedAt = %v, want %v (oldest regional image)", versions[0].PublishedAt, early)
	}
}

// An image without a creation time cannot be dated, so the source skips it
// rather than returning a version with no PublishedAt.
func TestGetVersionsSkipsImagesWithoutCreatedAt(t *testing.T) {
	const otherVersion = "1999.2.0"
	imgs := []images.Image{
		{ID: "undated", Name: imageName(testVersion)},
		{ID: "dated", Name: imageName(otherVersion), CreatedAt: testCreatedAt},
		// An undated active image must not shadow the dated queued one of its version.
		{ID: "undated-active", Name: imageName("1999.3.0"), Status: images.ImageStatusActive},
		{ID: "dated-queued", Name: imageName("1999.3.0"), Status: images.ImageStatusQueued, CreatedAt: testCreatedAt},
	}
	g := newRawTestGlance(t, GlanceParams{Regions: []string{testRegion}}, map[string][]images.Image{testRegion: imgs})
	// Default verbosity: the skip must be visible without enabling debug logs.
	var logged []string
	g.log = funcr.New(func(prefix, args string) { logged = append(logged, prefix+args) }, funcr.Options{})

	versions, err := g.GetVersions(context.Background())
	if err != nil {
		t.Fatalf("GetVersions: %v", err)
	}
	if len(logged) == 0 || !strings.Contains(strings.Join(logged, "\n"), "skipping image without creation time") {
		t.Errorf("want the skipped undated image logged at default verbosity, got %q", logged)
	}
	got := map[string]time.Time{}
	for _, v := range versions {
		got[v.Version] = v.PublishedAt
	}
	if len(got) != 2 || !got[otherVersion].Equal(testCreatedAt) || !got["1999.3.0"].Equal(testCreatedAt) {
		t.Errorf("want only %s and 1999.3.0 with PublishedAt %v, got %+v", otherVersion, testCreatedAt, versions)
	}
}
