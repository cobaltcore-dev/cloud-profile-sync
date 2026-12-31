// SPDX-FileCopyrightText: 2025 SAP SE or an SAP affiliate company
// SPDX-License-Identifier: Apache-2.0

package keppel

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cobaltcore-dev/cloud-profile-sync/api/v1alpha1"
	"github.com/cobaltcore-dev/cloud-profile-sync/cloudprofilesync/ossync"
)

// keppelHTTPClient is shared so connections are reused across reconciles.
var keppelHTTPClient = &http.Client{
	Timeout: 30 * time.Second,
	Transport: &http.Transport{
		TLSHandshakeTimeout: 10 * time.Second,
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
		},
	},
}

type keppelTag struct {
	Name     string `json:"name"`
	PushedAt int64  `json:"pushed_at"`
}

type keppelManifest struct {
	Digest string      `json:"digest"`
	Tags   []keppelTag `json:"tags"`
}

type keppelManifestsResponse struct {
	Manifests []keppelManifest `json:"manifests"`
	Truncated bool             `json:"truncated"`
}

// Enricher sets SourceImage.PublishedAt of images to the push time of their tag,
// read from the Keppel API of one host. Use a regional
// host that holds the full copy: replicas report later push times and a global
// host may not serve the API.
type Enricher struct {
	baseURL    string
	repository string // <account>/<repository-path>, as in the OCI reference
	http       *http.Client
	// pageSize lowers the page size of the listing (Keppel's maximum is 1000).
	pageSize int
}

// New returns an Enricher that reads the push times of cfg.Repository from the
// Keppel API at cfg.APIHost.
func New(cfg *v1alpha1.KeppelEnrichment) *Enricher {
	scheme := "https"
	if cfg.Insecure {
		scheme = "http"
	}
	base := url.URL{Scheme: scheme, Host: cfg.APIHost}
	return &Enricher{baseURL: base.String(), repository: cfg.Repository, http: keppelHTTPClient}
}

// Enrich sets PublishedAt on the images that have none to the push time of their
// tag. The input is not modified.
func (c *Enricher) Enrich(ctx context.Context, images []ossync.SourceImage) ([]ossync.SourceImage, error) {
	times, err := c.pushTimes(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch push times from %s/%s: %w", c.baseURL, c.repository, err)
	}
	// SourceImage.Version is the registry tag in its normalized form.
	byVersion := make(map[string]time.Time, len(times))
	for tag, at := range times {
		byVersion[ossync.NormalizeTag(tag)] = at
	}

	enriched := slices.Clone(images)
	for i := range enriched {
		if !enriched[i].PublishedAt.IsZero() {
			continue
		}
		if at, ok := byVersion[enriched[i].Version]; ok {
			enriched[i].PublishedAt = at
		}
	}
	return enriched, nil
}

// pushTimes returns the push time of every tag, keyed by the raw registry tag.
// It reads all pages, since Keppel truncates a listing at 1000 manifests.
func (c *Enricher) pushTimes(ctx context.Context) (map[string]time.Time, error) {
	manifestsURL, err := c.manifestsURL()
	if err != nil {
		return nil, fmt.Errorf("failed to build keppel URL: %w", err)
	}

	times := make(map[string]time.Time)
	marker := ""
	for {
		page, err := c.fetchPage(ctx, manifestsURL, marker)
		if err != nil {
			return nil, err
		}
		for _, m := range page.Manifests {
			for _, t := range m.Tags {
				if t.PushedAt == 0 {
					continue
				}
				times[t.Name] = time.Unix(t.PushedAt, 0)
			}
		}
		if !page.Truncated {
			return times, nil
		}

		// The next page starts after the last manifest of this one. A truncated
		// page without a new last digest would repeat itself forever.
		var last string
		if n := len(page.Manifests); n > 0 {
			last = page.Manifests[n-1].Digest
		}
		if last == "" || last == marker {
			return nil, fmt.Errorf("keppel listing is truncated but does not advance past marker %q", marker)
		}
		marker = last
	}
}

// fetchPage reads one page of the manifests listing, starting after marker.
func (c *Enricher) fetchPage(ctx context.Context, manifestsURL, marker string) (*keppelManifestsResponse, error) {
	query := url.Values{}
	if marker != "" {
		query.Set("marker", marker)
	}
	if c.pageSize > 0 {
		query.Set("limit", strconv.Itoa(c.pageSize))
	}
	pageURL := manifestsURL
	if len(query) > 0 {
		pageURL += "?" + query.Encode()
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("failed to create keppel request: %w", err)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 512))
		if readErr != nil {
			body = nil
		}
		return nil, fmt.Errorf("keppel request failed with status %d: %s", resp.StatusCode, string(body))
	}

	var result keppelManifestsResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode keppel response: %w", err)
	}
	return &result, nil
}

func (c *Enricher) manifestsURL() (string, error) {
	account, repo, err := splitKeppelRepository(c.repository)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s/keppel/v1/accounts/%s/repositories/%s/_manifests", c.baseURL, account, repo), nil
}

func splitKeppelRepository(repository string) (account, repo string, err error) {
	parts := strings.SplitN(repository, "/", 2)

	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", fmt.Errorf("invalid repository format %q, must be <account>/<repository-path>", repository)
	}

	return parts[0], parts[1], nil
}
