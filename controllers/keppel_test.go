// SPDX-FileCopyrightText: 2025 SAP SE or an SAP affiliate company
// SPDX-License-Identifier: Apache-2.0

package controllers_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2/content"
	"oras.land/oras-go/v2/registry/remote"

	"github.com/cobaltcore-dev/cloud-profile-sync/cloudprofilesync/ossync"
)

// registryBackendAddr is where the in-memory registry listens. registryAddr, the
// address the specs use, is a front that adds the Keppel API next to it, so a
// source with the default API host (its registry) finds both on one host.
const registryBackendAddr = "127.0.0.1:48083"

// defaultPushAge is how long ago a tag was pushed unless a spec says otherwise.
const defaultPushAge = time.Hour

// testKeppel stands in for the Keppel API: it lists the tags of a repository of
// the test registry with their push times.
type testKeppel struct {
	mu       sync.Mutex
	pushed   map[string]map[string]time.Time // repository -> raw tag -> push time (zero: none)
	failing  map[string]bool                 // repository -> answer with a server error
	maxPage  int                             // manifests per response, like Keppel's cap of 1000
	requests []string                        // repositories asked for, in order
}

func newTestKeppel() *testKeppel {
	return &testKeppel{pushed: map[string]map[string]time.Time{}, failing: map[string]bool{}, maxPage: 1000}
}

// setMaxPage lowers the page size until the spec ends, so a small repository
// spans several pages.
func (k *testKeppel) setMaxPage(n int) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.maxPage = n
	DeferCleanup(func() {
		k.mu.Lock()
		defer k.mu.Unlock()
		k.maxPage = 1000
	})
}

// setPushed overrides the push time of a tag until the spec ends. A zero time
// makes the API report no push time for it.
func (k *testKeppel) setPushed(repository, tag string, at time.Time) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.pushed[repository] == nil {
		k.pushed[repository] = map[string]time.Time{}
	}
	k.pushed[repository][tag] = at
	DeferCleanup(func() {
		k.mu.Lock()
		defer k.mu.Unlock()
		delete(k.pushed[repository], tag)
	})
}

// fail makes the API answer with a server error for the repository until the spec ends.
func (k *testKeppel) fail(repository string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.failing[repository] = true
	DeferCleanup(func() {
		k.mu.Lock()
		defer k.mu.Unlock()
		delete(k.failing, repository)
	})
}

// forget drops what was recorded for repository, such as the pushes that set it up.
func (l *manifestLog) forget(repository string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for key := range l.tags {
		if strings.HasPrefix(key, repository+":") {
			delete(l.tags, key)
		}
	}
}

// requested reports whether the API was asked for the repository.
func (k *testKeppel) requested(repository string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Contains(k.requests, repository)
}

// ServeHTTP serves GET /keppel/v1/accounts/<account>/repositories/<path>/_manifests.
func (k *testKeppel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	const prefix, suffix = "/keppel/v1/accounts/", "/_manifests"
	path := r.URL.Path
	if !strings.HasPrefix(path, prefix) || !strings.HasSuffix(path, suffix) {
		http.NotFound(w, r)
		return
	}
	account, rest, ok := strings.Cut(strings.TrimSuffix(strings.TrimPrefix(path, prefix), suffix), "/repositories/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	repository := account + "/" + rest

	k.mu.Lock()
	k.requests = append(k.requests, repository)
	failing := k.failing[repository]
	maxPage := k.maxPage
	overrides := make(map[string]time.Time, len(k.pushed[repository]))
	maps.Copy(overrides, k.pushed[repository])
	k.mu.Unlock()

	if failing {
		http.Error(w, "simulated keppel failure", http.StatusInternalServerError)
		return
	}

	repo, err := remote.NewRepository(registryBackendAddr + "/" + repository)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	repo.PlainHTTP = true
	type tag struct {
		Name     string `json:"name"`
		PushedAt int64  `json:"pushed_at"`
	}
	type manifest struct {
		Digest string `json:"digest"`
		Tags   []tag  `json:"tags"`
	}
	// One manifest per tag, digests in tag order, as the paging below needs.
	var manifests []manifest
	err = repo.Tags(r.Context(), "", func(names []string) error {
		for _, name := range names {
			at, overridden := overrides[name]
			if !overridden {
				at = time.Now().Add(-defaultPushAge)
			}
			var unix int64
			if !at.IsZero() {
				unix = at.Unix()
			}
			manifests = append(manifests, manifest{Tags: []tag{{Name: name, PushedAt: unix}}})
		}
		return nil
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	slices.SortFunc(manifests, func(a, b manifest) int { return strings.Compare(a.Tags[0].Name, b.Tags[0].Name) })
	for i := range manifests {
		manifests[i].Digest = fmt.Sprintf("sha256:%064d", i+1)
	}

	// Page like Keppel: `marker` continues after a digest, `limit` can only lower
	// the page size, and truncated says that more follow.
	limit := maxPage
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, convErr := strconv.Atoi(v); convErr == nil && n < limit {
			limit = n
		}
	}
	remaining := manifests
	if marker := r.URL.Query().Get("marker"); marker != "" {
		i := slices.IndexFunc(manifests, func(m manifest) bool { return m.Digest > marker })
		if i < 0 {
			i = len(manifests)
		}
		remaining = manifests[i:]
	}
	body := map[string]any{"manifests": remaining}
	if len(remaining) > limit {
		body = map[string]any{"manifests": remaining[:limit], "truncated": true}
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(body); err != nil {
		GinkgoWriter.Println("writing keppel response:", err)
	}
}

// newRegistryFront returns the handler served at registryAddr: the Keppel API
// under /keppel/ and the registry for everything else.
func newRegistryFront(keppel http.Handler) http.Handler {
	proxy := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: registryBackendAddr})
	mux := http.NewServeMux()
	mux.Handle("/keppel/", keppel)
	mux.Handle("/", manifestRequests.record(proxy))
	return mux
}

// manifestRequests records the tags whose manifest the registry was asked for.
var manifestRequests = &manifestLog{}

type manifestLog struct {
	mu   sync.Mutex
	tags map[string]struct{} // "<repository>:<tag>"
}

func (l *manifestLog) record(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if repo, tag, ok := parseManifestPath(r.URL.Path); ok {
			l.mu.Lock()
			if l.tags == nil {
				l.tags = map[string]struct{}{}
			}
			l.tags[repo+":"+tag] = struct{}{}
			l.mu.Unlock()
		}
		next.ServeHTTP(w, r)
	})
}

// requested reports whether the manifest of tag in repository was requested.
func (l *manifestLog) requested(repository, tag string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.tags[repository+":"+tag]
	return ok
}

// parseManifestPath splits /v2/<repository>/manifests/<reference>.
func parseManifestPath(path string) (repository, reference string, ok bool) {
	rest, found := strings.CutPrefix(path, "/v2/")
	if !found {
		return "", "", false
	}
	return strings.CutLast(rest, "/manifests/")
}

// pushImage pushes an image index tagged tag to repository of the test registry.
// The annotations are what the OCI source reads; architecture defaults to amd64.
func pushImage(ctx context.Context, repository, tag string, annotations map[string]string) {
	GinkgoHelper()
	repo, err := remote.NewRepository(registryAddr + "/" + repository)
	Expect(err).To(Succeed())
	repo.PlainHTTP = true

	all := map[string]string{ossync.ArchitectureCapability: "amd64"}
	maps.Copy(all, annotations)
	Expect(repo.Push(ctx, ocispec.DescriptorEmptyJSON, strings.NewReader("{}"))).To(Succeed())
	index := ocispec.Index{
		SchemaVersion: 2,
		Manifests:     []ocispec.Descriptor{{MediaType: ocispec.MediaTypeImageManifest, Digest: ocispec.DescriptorEmptyJSON.Digest}},
		Annotations:   all,
	}
	blob, err := json.Marshal(index)
	Expect(err).To(Succeed())
	desc := content.NewDescriptorFromBytes(ocispec.MediaTypeImageIndex, blob)
	Expect(repo.PushReference(ctx, desc, bytes.NewReader(blob), tag)).To(Succeed())
}
