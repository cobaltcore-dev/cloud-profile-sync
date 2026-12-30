// SPDX-FileCopyrightText: 2025 SAP SE or an SAP affiliate company
// SPDX-License-Identifier: Apache-2.0

package oci_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2/content"
	"oras.land/oras-go/v2/registry/remote"

	"github.com/cobaltcore-dev/cloud-profile-sync/api/v1alpha1"
	"github.com/cobaltcore-dev/cloud-profile-sync/cloudprofilesync/ocirepo"
	"github.com/cobaltcore-dev/cloud-profile-sync/cloudprofilesync/ossync"
	"github.com/cobaltcore-dev/cloud-profile-sync/cloudprofilesync/ossync/source/oci"
)

// manifestRecorder is a reverse proxy in front of the test registry that
// records which manifest references were requested through it.
type manifestRecorder struct {
	server *httptest.Server
	mu     sync.Mutex
	refs   map[string]struct{}
}

func newManifestRecorder() *manifestRecorder {
	target, err := url.Parse("http://" + registryAddr)
	Expect(err).To(Succeed())
	proxy := httputil.NewSingleHostReverseProxy(target)
	r := &manifestRecorder{refs: map[string]struct{}{}}
	r.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if _, ref, ok := strings.Cut(req.URL.Path, "/manifests/"); ok {
			r.mu.Lock()
			r.refs[ref] = struct{}{}
			r.mu.Unlock()
		}
		proxy.ServeHTTP(w, req)
	}))
	return r
}

func (r *manifestRecorder) host() string { return strings.TrimPrefix(r.server.URL, "http://") }

func (r *manifestRecorder) requested() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.refs))
	for ref := range r.refs {
		out = append(out, ref)
	}
	return out
}

var _ = Describe("OCI tag filter", func() {
	var recorder *manifestRecorder

	BeforeEach(func() { recorder = newManifestRecorder() })
	AfterEach(func() { recorder.server.Close() })

	pushTag := func(ctx SpecContext, repoName, tag, version string) {
		repo, err := remote.NewRepository(registryAddr + "/" + repoName)
		Expect(err).To(Succeed())
		repo.PlainHTTP = true
		index := ocispec.Index{
			SchemaVersion: 2,
			Manifests:     []ocispec.Descriptor{{MediaType: ocispec.MediaTypeImageManifest, Size: 0, Digest: ocispec.DescriptorEmptyJSON.Digest}},
			Annotations:   map[string]string{"architecture": "amd64", "version": version},
		}
		blob, err := json.Marshal(index)
		Expect(err).To(Succeed())
		desc := content.NewDescriptorFromBytes(ocispec.MediaTypeImageIndex, blob)
		Expect(repo.Push(ctx, ocispec.DescriptorEmptyJSON, strings.NewReader("{}"))).To(Succeed())
		Expect(repo.PushReference(ctx, desc, bytes.NewReader(blob), tag)).To(Succeed())
	}

	newSource := func(repoName string, cfg *v1alpha1.MachineImageConfig, referenced ...string) *oci.OCI {
		ref := make(map[string]struct{}, len(referenced))
		for _, r := range referenced {
			ref[r] = struct{}{}
		}
		lc, err := ossync.NewImageLifecycle(logr.Discard(), cfg, "test", ref, time.Now())
		Expect(err).To(Succeed())
		o, err := oci.NewOCI(ocirepo.Params{Registry: recorder.host(), Repository: repoName, Insecure: true}, 4, logr.Discard(), nil, nil, lc.TagFilter())
		Expect(err).To(Succeed())
		return o
	}

	It("does not fetch manifests of tags excluded by the allowlist", func(ctx SpecContext) {
		pushTag(ctx, "tagfilter-allow", "2150.1.0-baremetal-sci-usi-amd64", "2150.1.0")
		pushTag(ctx, "tagfilter-allow", "2254.0.0-baremetal-sci-usi-amd64", "2254.0.0")
		pushTag(ctx, "tagfilter-allow", "2428.0.0-baremetal-sci-usi-amd64", "2428.0.0")

		o := newSource("tagfilter-allow", &v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{"2254.*"}})
		versions, err := o.GetVersions(ctx)
		Expect(err).To(Succeed())
		Expect(versions).To(HaveLen(1))
		Expect(versions[0].CleanVersion).To(Equal("2254.0.0"))
		Expect(recorder.requested()).To(ConsistOf("2254.0.0-baremetal-sci-usi-amd64"))
	})

	It("does not fetch manifests of blocked tags", func(ctx SpecContext) {
		pushTag(ctx, "tagfilter-block", "2150.1.0-baremetal-sci-usi-amd64", "2150.1.0")
		pushTag(ctx, "tagfilter-block", "2254.0.0-baremetal-sci-usi-amd64", "2254.0.0")

		o := newSource("tagfilter-block", &v1alpha1.MachineImageConfig{BlockedVersions: []string{"2150.1.0"}})
		versions, err := o.GetVersions(ctx)
		Expect(err).To(Succeed())
		Expect(versions).To(HaveLen(1))
		Expect(recorder.requested()).To(ConsistOf("2254.0.0-baremetal-sci-usi-amd64"))
	})

	It("still fetches an excluded tag that is referenced by a Shoot", func(ctx SpecContext) {
		pushTag(ctx, "tagfilter-ref", "2150.1.0-baremetal-sci-usi-amd64", "2150.1.0")
		pushTag(ctx, "tagfilter-ref", "2254.0.0-baremetal-sci-usi-amd64", "2254.0.0")

		o := newSource("tagfilter-ref", &v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{"2254.*"}}, "2150.1.0")
		versions, err := o.GetVersions(ctx)
		Expect(err).To(Succeed())
		Expect(versions).To(HaveLen(2))
		Expect(recorder.requested()).To(ConsistOf("2150.1.0-baremetal-sci-usi-amd64", "2254.0.0-baremetal-sci-usi-amd64"))
	})

	It("returns no versions and no error when every tag is excluded", func(ctx SpecContext) {
		pushTag(ctx, "tagfilter-none", "2150.1.0-baremetal-sci-usi-amd64", "2150.1.0")
		pushTag(ctx, "tagfilter-none", "2254.0.0-baremetal-sci-usi-amd64", "2254.0.0")

		o := newSource("tagfilter-none", &v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{"9999.*"}})
		versions, err := o.GetVersions(ctx)
		Expect(err).To(Succeed())
		Expect(versions).To(BeEmpty())
		Expect(recorder.requested()).To(BeEmpty())
	})

	It("logs at info level when every tag is excluded", func(ctx SpecContext) {
		pushTag(ctx, "tagfilter-log", "2150.1.0-baremetal-sci-usi-amd64", "2150.1.0")
		pushTag(ctx, "tagfilter-log", "2254.0.0-baremetal-sci-usi-amd64", "2254.0.0")

		var logs strings.Builder
		log := funcr.New(func(prefix, args string) { logs.WriteString(prefix + args + "\n") }, funcr.Options{Verbosity: 0})
		lc, err := ossync.NewImageLifecycle(logr.Discard(), &v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{"9999.*"}}, "test", nil, time.Now())
		Expect(err).To(Succeed())
		o, err := oci.NewOCI(ocirepo.Params{Registry: recorder.host(), Repository: "tagfilter-log", Insecure: true}, 4, log.WithValues("image", "the-image"), nil, nil, lc.TagFilter())
		Expect(err).To(Succeed())

		versions, err := o.GetVersions(ctx)
		Expect(err).To(Succeed())
		Expect(versions).To(BeEmpty())
		Expect(logs.String()).To(And(
			ContainSubstring("all OCI tags were excluded by the blocklist/allowlist"),
			ContainSubstring(`"image"="the-image"`),
			ContainSubstring(`"repository"="tagfilter-log"`),
			ContainSubstring(`"tags"=2`),
		))
	})

	It("does not log the all-excluded message when some tag is admitted", func(ctx SpecContext) {
		pushTag(ctx, "tagfilter-nolog", "2150.1.0-baremetal-sci-usi-amd64", "2150.1.0")
		pushTag(ctx, "tagfilter-nolog", "2254.0.0-baremetal-sci-usi-amd64", "2254.0.0")

		var logs strings.Builder
		log := funcr.New(func(prefix, args string) { logs.WriteString(prefix + args + "\n") }, funcr.Options{Verbosity: 0})
		lc, err := ossync.NewImageLifecycle(logr.Discard(), &v1alpha1.MachineImageConfig{AllowedVersionPatterns: []string{"2254.*"}}, "test", nil, time.Now())
		Expect(err).To(Succeed())
		o, err := oci.NewOCI(ocirepo.Params{Registry: recorder.host(), Repository: "tagfilter-nolog", Insecure: true}, 4, log, nil, nil, lc.TagFilter())
		Expect(err).To(Succeed())

		versions, err := o.GetVersions(ctx)
		Expect(err).To(Succeed())
		Expect(versions).To(HaveLen(1))
		Expect(logs.String()).NotTo(ContainSubstring("all OCI tags were excluded"))
	})

	It("fetches every tag when no tag filter is configured", func(ctx SpecContext) {
		pushTag(ctx, "tagfilter-off", "1.0.0", "1.0.0")
		pushTag(ctx, "tagfilter-off", "2.0.0", "2.0.0")

		o, err := oci.NewOCI(ocirepo.Params{Registry: recorder.host(), Repository: "tagfilter-off", Insecure: true}, 4, logr.Discard(), nil, nil, nil)
		Expect(err).To(Succeed())
		versions, err := o.GetVersions(ctx)
		Expect(err).To(Succeed())
		Expect(versions).To(HaveLen(2))
		Expect(recorder.requested()).To(ConsistOf("1.0.0", "2.0.0"))
	})
})
