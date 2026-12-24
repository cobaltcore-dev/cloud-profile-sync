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
	"strconv"
	"strings"
	"time"
)

// The OCI source only supports Keppel registries: the publish time of an image
// (SourceImage.PublishedAt) is the tag's push time, which only Keppel reports,
// through its own API next to the OCI one.
//
// That API is not served by the anycast hostname (keppel.global.cloud.sap), only
// by regional Keppel hosts, so source.oci.registry has to be a regional host.
// Replica regions know just the tags that were pulled through them and report
// their own, later push times, so use the host that holds the full copy.

// keppelHTTPClient is shared by all clients so connections are reused across
// reconciles instead of a new transport being created for every lookup.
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
	// Truncated is set when the repository has more manifests than one page holds.
	Truncated bool `json:"truncated"`
}

// KeppelPushTimes reads the push times of the tags of one repository from the
// Keppel API of one host.
type KeppelPushTimes struct {
	baseURL    string
	repository string // <account>/<repository-path>, as in the OCI reference
	http       *http.Client
	// pageSize asks Keppel for pages of at most this many manifests (its own
	// maximum is 1000). Zero uses the server's default. Tests lower it.
	pageSize int
}

// NewPushTimes reads the push times of the tags of repository (<account>/<path>)
// from the Keppel API served at apiHost (hostname[:port]). The API is spoken
// over HTTPS, or plain HTTP when insecure is set, like the registry itself.
func NewPushTimes(apiHost, repository string, insecure bool) *KeppelPushTimes {
	scheme := "https"
	if insecure {
		scheme = "http"
	}
	base := url.URL{Scheme: scheme, Host: apiHost}
	return &KeppelPushTimes{baseURL: base.String(), repository: repository, http: keppelHTTPClient}
}

// PushTimes returns the push time of every tag in the repository, keyed by the
// raw registry tag. Tags the API reports without a push time are left out.
//
// Keppel lists at most 1000 manifests per request and marks a cut-off listing as
// truncated, so all pages are read: stopping at the first would silently drop
// the tags of a large repository.
func (c *KeppelPushTimes) PushTimes(ctx context.Context) (map[string]time.Time, error) {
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
func (c *KeppelPushTimes) fetchPage(ctx context.Context, manifestsURL, marker string) (*keppelManifestsResponse, error) {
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

func (c *KeppelPushTimes) manifestsURL() (string, error) {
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
