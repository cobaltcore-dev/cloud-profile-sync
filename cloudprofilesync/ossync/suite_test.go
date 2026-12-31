// SPDX-FileCopyrightText: 2025 SAP SE or an SAP affiliate company
// SPDX-License-Identifier: Apache-2.0

package ossync_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/distribution/distribution/v3/configuration"
	"github.com/distribution/distribution/v3/registry"
	_ "github.com/distribution/distribution/v3/registry/storage/driver/inmemory"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/cobaltcore-dev/cloud-profile-sync/cloudprofilesync/ossync"
)

func TestSource(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Cloudprofilesync Suite")
}

type MockSource struct {
	images []ossync.SourceImage
}

// mockPublishedAt is the publish time the mock gives the images that have none:
// Fetch drops undated images, and most specs are not about dates.
var mockPublishedAt = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func (m *MockSource) GetVersions(ctx context.Context) ([]ossync.SourceImage, error) {
	images := slices.Clone(m.images)
	for i := range images {
		if images[i].PublishedAt.IsZero() {
			images[i].PublishedAt = mockPublishedAt
		}
	}
	return images, nil
}

type MockProvider struct{}

func (m *MockProvider) Configure(_ *runtime.RawExtension, versions []ossync.SourceImage) (*runtime.RawExtension, error) {
	data, err := json.Marshal(versions)
	if err != nil {
		return nil, err
	}
	return &runtime.RawExtension{Raw: data}, nil
}

// captureFilter drops a single version by name; used in Fetch-with-filter tests.
type captureFilter struct{ drop string }

func (f *captureFilter) Filter(images []ossync.SourceImage) []ossync.SourceImage {
	out := images[:0:0]
	for _, img := range images {
		if img.Version != f.drop {
			out = append(out, img)
		}
	}
	return out
}

const registryAddr = "127.0.0.1:48080"

var (
	mockSource MockSource
	reg        *registry.Registry
	stop       context.CancelFunc
)

var _ = BeforeSuite(func() {
	mockSource = MockSource{}
	ctx, cancel := context.WithCancel(context.Background())
	stop = cancel
	var err error

	reg, err = registry.NewRegistry(ctx, &configuration.Configuration{
		Storage:    configuration.Storage{"inmemory": map[string]any{}},
		HTTP:       configuration.HTTP{Addr: registryAddr},
		Validation: configuration.Validation{Disabled: true},
		Log:        configuration.Log{Level: "error", AccessLog: configuration.AccessLog{Disabled: true}},
	})
	Expect(err).To(Succeed())
	go func() {
		defer GinkgoRecover()
		Expect(reg.ListenAndServe()).To(MatchError(http.ErrServerClosed))
	}()
	Eventually(func(g Gomega) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+registryAddr, http.NoBody)
		g.Expect(err).To(Succeed())
		res, err := http.DefaultClient.Do(req)
		g.Expect(err).To(Succeed())
		defer res.Body.Close()
		return nil
	}).Should(Succeed())
})

var _ = AfterSuite(func(ctx SpecContext) {
	stop()
	Expect(reg.Shutdown(ctx)).To(Succeed())
})
