// SPDX-FileCopyrightText: 2025 SAP SE or an SAP affiliate company
// SPDX-License-Identifier: Apache-2.0

package keppel

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/cobaltcore-dev/cloud-profile-sync/api/v1alpha1"
	"github.com/cobaltcore-dev/cloud-profile-sync/cloudprofilesync/ossync"
)

// writeBody writes a fixed test response; a write error is logged, since a
// handler goroutine must not fail the spec directly.
func writeBody(w http.ResponseWriter, body string) {
	if _, err := io.WriteString(w, body); err != nil {
		GinkgoWriter.Println("writing test response:", err)
	}
}

var _ = Describe("splitKeppelRepository", func() {
	DescribeTable("splits <account>/<repository-path>",
		func(repository, wantAccount, wantRepo string) {
			account, repo, err := splitKeppelRepository(repository)
			Expect(err).To(Succeed())
			Expect(account).To(Equal(wantAccount))
			Expect(repo).To(Equal(wantRepo))
		},
		Entry("valid repository", "myaccount/myrepo", "myaccount", "myrepo"),
		Entry("nested path", "myaccount/my/nested/repo", "myaccount", "my/nested/repo"),
	)

	DescribeTable("rejects malformed repositories",
		func(repository string) {
			_, _, err := splitKeppelRepository(repository)
			Expect(err).To(HaveOccurred())
		},
		Entry("missing separator", "noslash"),
		Entry("empty account", "/myrepo"),
		Entry("empty repo", "myaccount/"),
	)
})

var _ = Describe("Enricher.pushTimes", func() {
	var (
		srv     *httptest.Server
		handler http.HandlerFunc
		gotPath string
		queries []string
		forRepo func(repository string) *Enricher
	)

	BeforeEach(func() {
		gotPath = ""
		queries = nil
		handler = nil
		srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			queries = append(queries, r.URL.RawQuery)
			handler(w, r)
		}))
		forRepo = func(repository string) *Enricher {
			return &Enricher{baseURL: srv.URL, repository: repository, http: srv.Client()}
		}
	})

	AfterEach(func() { srv.Close() })

	It("returns the push time of every tag, keyed by raw tag, from the account's manifests", func(ctx SpecContext) {
		handler = func(w http.ResponseWriter, _ *http.Request) {
			writeBody(w, `{"manifests":[
				{"digest":"sha256:a","pushed_at":100,"tags":[{"name":"1.0.0","pushed_at":1700000000},{"name":"1.0.1_abc","pushed_at":1700003600}]},
				{"digest":"sha256:b","pushed_at":200,"tags":[{"name":"2.0.0","pushed_at":1700007200}]},
				{"digest":"sha256:c","pushed_at":300,"tags":[]}
			]}`)
		}

		times, err := forRepo("mirror/gardenlinux/gardenlinux").pushTimes(ctx)
		Expect(err).To(Succeed())
		Expect(gotPath).To(Equal("/keppel/v1/accounts/mirror/repositories/gardenlinux/gardenlinux/_manifests"))
		Expect(times).To(Equal(map[string]time.Time{
			"1.0.0":     time.Unix(1700000000, 0),
			"1.0.1_abc": time.Unix(1700003600, 0),
			"2.0.0":     time.Unix(1700007200, 0),
		}))
	})

	It("leaves out tags that have no push time", func(ctx SpecContext) {
		handler = func(w http.ResponseWriter, _ *http.Request) {
			writeBody(w, `{"manifests":[{"tags":[{"name":"1.0.0","pushed_at":0},{"name":"2.0.0","pushed_at":1700000000}]}]}`)
		}
		times, err := forRepo("account/repo").pushTimes(ctx)
		Expect(err).To(Succeed())
		Expect(times).To(HaveLen(1))
		Expect(times).To(HaveKey("2.0.0"))
	})

	It("reports the status and body of a failed request, e.g. the anycast host's 405", func(ctx SpecContext) {
		handler = func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "GET /keppel/v1/x/_manifests endpoint is not supported for anycast requests", http.StatusMethodNotAllowed)
		}
		_, err := forRepo("account/repo").pushTimes(ctx)
		Expect(err).To(MatchError(And(ContainSubstring("405"), ContainSubstring("anycast"))))
	})

	It("reports a repository that does not exist on this Keppel", func(ctx SpecContext) {
		handler = func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "repository not found", http.StatusNotFound)
		}
		_, err := forRepo("account/repo").pushTimes(ctx)
		Expect(err).To(MatchError(And(ContainSubstring("404"), ContainSubstring("repository not found"))))
	})

	It("fails on a response that is not JSON", func(ctx SpecContext) {
		handler = func(w http.ResponseWriter, _ *http.Request) { writeBody(w, "<html>not keppel</html>") }
		_, err := forRepo("account/repo").pushTimes(ctx)
		Expect(err).To(MatchError(ContainSubstring("decode")))
	})

	It("rejects a malformed repository without making a request", func(ctx SpecContext) {
		handler = func(http.ResponseWriter, *http.Request) { Fail("no request expected") }
		_, err := forRepo("noslash").pushTimes(ctx)
		Expect(err).To(HaveOccurred())
		Expect(gotPath).To(BeEmpty())
	})
	Describe("with a listing that spans several pages", func() {
		// pagedHandler serves manifests the way Keppel does: ordered by digest, at
		// most maxPage per response, `marker` meaning "digests after this one",
		// `limit` lowering the page size, and truncated set when more follow.
		pagedHandler := func(manifests []keppelManifest, maxPage int) http.HandlerFunc {
			sorted := slices.Clone(manifests)
			slices.SortFunc(sorted, func(a, b keppelManifest) int { return strings.Compare(a.Digest, b.Digest) })
			return func(w http.ResponseWriter, r *http.Request) {
				limit := maxPage
				if v := r.URL.Query().Get("limit"); v != "" {
					n, err := strconv.Atoi(v)
					Expect(err).To(Succeed())
					limit = min(limit, n)
				}
				rest := sorted
				if marker := r.URL.Query().Get("marker"); marker != "" {
					i := slices.IndexFunc(sorted, func(m keppelManifest) bool { return m.Digest > marker })
					if i < 0 {
						i = len(sorted)
					}
					rest = sorted[i:]
				}
				page := keppelManifestsResponse{Manifests: rest}
				if len(rest) > limit {
					page.Manifests, page.Truncated = rest[:limit], true
				}
				if page.Manifests == nil {
					page.Manifests = []keppelManifest{}
				}
				w.Header().Set("Content-Type", "application/json")
				Expect(json.NewEncoder(w).Encode(page)).To(Succeed())
			}
		}
		manifest := func(i int, tag string, at int64) keppelManifest {
			return keppelManifest{Digest: fmt.Sprintf("sha256:%064d", i), Tags: []keppelTag{{Name: tag, PushedAt: at}}}
		}
		five := func() []keppelManifest {
			return []keppelManifest{
				manifest(1, "1.0.0", 1700000001), manifest(2, "2.0.0", 1700000002), manifest(3, "3.0.0", 1700000003),
				manifest(4, "4.0.0", 1700000004), manifest(5, "5.0.0", 1700000005),
			}
		}

		It("reads every page, following the marker, so no tag is dropped", func(ctx SpecContext) {
			handler = pagedHandler(five(), 1000)
			client := forRepo("account/repo")
			client.pageSize = 2

			times, err := client.pushTimes(ctx)
			Expect(err).To(Succeed())
			Expect(times).To(HaveLen(5))
			Expect(times["5.0.0"]).To(Equal(time.Unix(1700000005, 0)))

			// Three pages: the first has no marker, each next one continues after the
			// last digest of the previous page.
			Expect(queries).To(Equal([]string{
				"limit=2",
				"limit=2&marker=" + url.QueryEscape(fmt.Sprintf("sha256:%064d", 2)),
				"limit=2&marker=" + url.QueryEscape(fmt.Sprintf("sha256:%064d", 4)),
			}))
		})

		It("follows pages when the server's own page size is the limit, without asking for one", func(ctx SpecContext) {
			handler = pagedHandler(five(), 2) // like Keppel's cap of 1000, scaled down
			times, err := forRepo("account/repo").pushTimes(ctx)
			Expect(err).To(Succeed())
			Expect(times).To(HaveLen(5))
			Expect(queries).To(HaveLen(3))
			Expect(queries[0]).To(BeEmpty())
		})

		It("makes a single request when the listing fills exactly one page", func(ctx SpecContext) {
			handler = pagedHandler(five(), 5)
			times, err := forRepo("account/repo").pushTimes(ctx)
			Expect(err).To(Succeed())
			Expect(times).To(HaveLen(5))
			Expect(queries).To(HaveLen(1))
		})

		It("fails instead of looping when a truncated page does not advance", func(ctx SpecContext) {
			stuck := manifest(1, "1.0.0", 1700000001)
			handler = func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				Expect(json.NewEncoder(w).Encode(keppelManifestsResponse{Manifests: []keppelManifest{stuck}, Truncated: true})).To(Succeed())
			}
			_, err := forRepo("account/repo").pushTimes(ctx)
			Expect(err).To(MatchError(ContainSubstring("does not advance")))
			Expect(queries).To(HaveLen(2)) // the second request has the marker that makes it detectable
		})

		It("fails when a truncated page has no manifests to continue from", func(ctx SpecContext) {
			handler = func(w http.ResponseWriter, _ *http.Request) {
				writeBody(w, `{"manifests":[],"truncated":true}`)
			}
			_, err := forRepo("account/repo").pushTimes(ctx)
			Expect(err).To(MatchError(ContainSubstring("does not advance")))
			Expect(queries).To(HaveLen(1))
		})

		It("reports a failure on a later page instead of returning the tags read so far", func(ctx SpecContext) {
			paged := pagedHandler(five(), 2)
			handler = func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("marker") != "" {
					http.Error(w, "boom", http.StatusInternalServerError)
					return
				}
				paged(w, r)
			}
			times, err := forRepo("account/repo").pushTimes(ctx)
			Expect(err).To(MatchError(And(ContainSubstring("500"), ContainSubstring("boom"))))
			Expect(times).To(BeNil())
		})
	})

})

var _ = Describe("Enricher.Enrich", func() {
	var (
		srv     *httptest.Server
		handler http.HandlerFunc
		client  *Enricher
	)

	BeforeEach(func() {
		srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler(w, r) }))
		client = &Enricher{baseURL: srv.URL, repository: "account/repo", http: srv.Client()}
	})

	AfterEach(func() { srv.Close() })

	It("dates an image from the push time of its tag, matching the normalized tag", func(ctx SpecContext) {
		handler = func(w http.ResponseWriter, _ *http.Request) {
			writeBody(w, `{"manifests":[{"tags":[{"name":"1.0.0","pushed_at":1700000000},{"name":"1.0.1_abc","pushed_at":1700003600}]}]}`)
		}
		images := []ossync.SourceImage{{Version: "1.0.0"}, {Version: "1.0.1+abc"}, {Version: "9.9.9"}}

		got, err := client.Enrich(ctx, images)
		Expect(err).To(Succeed())
		Expect(got[0].PublishedAt).To(Equal(time.Unix(1700000000, 0)))
		Expect(got[1].PublishedAt).To(Equal(time.Unix(1700003600, 0)))
		Expect(got[2].PublishedAt.IsZero()).To(BeTrue(), "a tag Keppel does not know stays undated")
		Expect(images[0].PublishedAt.IsZero()).To(BeTrue(), "the input is not modified")
	})

	It("never overwrites a publish time that is already set", func(ctx SpecContext) {
		handler = func(w http.ResponseWriter, _ *http.Request) {
			writeBody(w, `{"manifests":[{"tags":[{"name":"1.0.0","pushed_at":1700000000}]}]}`)
		}
		set := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

		got, err := client.Enrich(ctx, []ossync.SourceImage{{Version: "1.0.0", PublishedAt: set}})
		Expect(err).To(Succeed())
		Expect(got[0].PublishedAt).To(Equal(set))
	})

	It("names the repository when the push times cannot be fetched", func(ctx SpecContext) {
		handler = func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "boom", http.StatusInternalServerError) }

		_, err := client.Enrich(ctx, []ossync.SourceImage{{Version: "1.0.0"}})
		Expect(err).To(MatchError(And(
			ContainSubstring("failed to fetch push times from"),
			ContainSubstring("account/repo"),
			ContainSubstring("status 500"),
		)))
	})
})

var _ = Describe("New", func() {
	It("talks HTTPS to the API host and keeps the repository", func() {
		c := New(&v1alpha1.KeppelEnrichment{APIHost: "keppel.region.example.com", Repository: "account/repo"})
		Expect(c.baseURL).To(Equal("https://keppel.region.example.com"))
		Expect(c.repository).To(Equal("account/repo"))
	})

	It("talks plain HTTP when insecure", func() {
		Expect(New(&v1alpha1.KeppelEnrichment{APIHost: "127.0.0.1:48081", Repository: "account/repo", Insecure: true}).baseURL).To(Equal("http://127.0.0.1:48081"))
	})
})
