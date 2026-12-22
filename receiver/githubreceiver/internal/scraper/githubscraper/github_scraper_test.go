// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package githubscraper // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/githubreceiver"

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Khan/genqlient/graphql"
	"github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/receiver"
	"go.opentelemetry.io/collector/receiver/receivertest"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/golden"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest/pmetrictest"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/githubreceiver/internal/metadata"
)

func TestNewGitHubScraper(t *testing.T) {
	factory := Factory{}
	defaultConfig := factory.CreateDefaultConfig()

	s := newGitHubScraper(receiver.Settings{}, defaultConfig.(*Config))

	assert.NotNil(t, s)
}

func TestScrape(t *testing.T) {
	testCases := []struct {
		desc     string
		server   *http.ServeMux
		testFile string
	}{
		{
			desc: "TestNoRepos",
			server: MockServer(&responses{
				scrape: true,
				checkLoginResponse: loginResponse{
					checkLogin: checkLoginResponse{
						Organization: checkLoginOrganization{
							Login: "open-telemetry",
						},
					},
					responseCode: http.StatusOK,
				},
				repoResponse: repoResponse{
					repos: []getRepoDataBySearchSearchSearchResultItemConnection{
						{
							RepositoryCount: 0,
							Nodes:           []SearchNode{},
						},
					},
					responseCode: http.StatusOK,
				},
			}),
			testFile: "expected_no_repos.yaml",
		},
		{
			desc: "TestHappyPath",
			server: MockServer(&responses{
				scrape: true,
				checkLoginResponse: loginResponse{
					checkLogin: checkLoginResponse{
						Organization: checkLoginOrganization{
							Login: "open-telemetry",
						},
					},
					responseCode: http.StatusOK,
				},
				repoResponse: repoResponse{
					repos: []getRepoDataBySearchSearchSearchResultItemConnection{
						{
							RepositoryCount: 1,
							Nodes: []SearchNode{
								&SearchNodeRepository{
									Name: "repo1",
								},
							},
							PageInfo: getRepoDataBySearchSearchSearchResultItemConnectionPageInfo{
								HasNextPage: false,
							},
						},
					},
					responseCode: http.StatusOK,
				},
				prResponse: prResponse{
					prs: []getPullRequestDataRepositoryPullRequestsPullRequestConnection{
						{
							PageInfo: getPullRequestDataRepositoryPullRequestsPullRequestConnectionPageInfo{
								HasNextPage: false,
							},
							Nodes: []PullRequestNode{
								{
									Merged: false,
								},
							},
						},
					},
					responseCode: http.StatusOK,
				},
				mergedPRResponse: mergedPRResponse{
					prs: []getMergedPullRequestDataRepositoryPullRequestsPullRequestConnection{
						{
							PageInfo: getMergedPullRequestDataRepositoryPullRequestsPullRequestConnectionPageInfo{
								HasPreviousPage: false,
							},
							Nodes: []MergedPullRequestNode{
								{
									Merged: true,
								},
							},
						},
					},
					responseCode: http.StatusOK,
				},
				branchResponse: branchResponse{
					branches: []getBranchDataRepositoryRefsRefConnection{
						{
							TotalCount: 1,
							Nodes: []BranchNode{
								{
									Name: "main",
									Compare: BranchNodeCompareComparison{
										AheadBy:  0,
										BehindBy: 1,
									},
								},
							},
							PageInfo: getBranchDataRepositoryRefsRefConnectionPageInfo{
								HasNextPage: false,
							},
						},
					},
					responseCode: http.StatusOK,
				},
				commitResponse: commitResponse{
					commits: []BranchHistoryTargetCommit{
						{
							History: BranchHistoryTargetCommitHistoryCommitHistoryConnection{
								Nodes: []CommitNode{
									{
										CommittedDate: time.Now().AddDate(0, 0, -1),
										Additions:     10,
										Deletions:     9,
									},
								},
							},
						},
					},
					responseCode: http.StatusOK,
				},
				contribResponse: contribResponse{
					contribs: [][]*github.Contributor{
						{
							{
								ID: new(int64(1)),
							},
						},
					},
					responseCode: http.StatusOK,
				},
			}),
			testFile: "expected_happy_path.yaml",
		},
	}
	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			server := httptest.NewServer(tc.server)
			defer server.Close()

			cfg := &Config{MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig()}

			ghs := newGitHubScraper(receivertest.NewNopSettings(metadata.Type), cfg)
			ghs.cfg.GitHubOrg = "open-telemetry"
			ghs.cfg.ClientConfig.Endpoint = server.URL

			err := ghs.start(t.Context(), componenttest.NewNopHost())
			require.NoError(t, err)

			actualMetrics, err := ghs.scrape(t.Context())
			require.NoError(t, err)

			expectedFile := filepath.Join("testdata", "scraper", tc.testFile)

			// Due to the generative nature of the code we're using through
			// genqlient. The tests happy path changes, and needs to be rebuilt
			// to satisfy the unit tests. When the metadata.yaml changes, and
			// code is introduced, or removed. We'll need to update the metrics
			// by uncommenting the below and running `make test` to generate
			// it. Then we're safe to comment this out again and see happy
			// tests.
			// golden.WriteMetrics(t, expectedFile, actualMetrics)

			expectedMetrics, err := golden.ReadMetrics(expectedFile)
			require.NoError(t, err)
			require.NoError(t, pmetrictest.CompareMetrics(
				expectedMetrics,
				actualMetrics,
				pmetrictest.IgnoreMetricDataPointsOrder(),
				pmetrictest.IgnoreTimestamp(),
				pmetrictest.IgnoreStartTimestamp(),
				pmetrictest.IgnoreMetricValues(
					"vcs.ref.time",
					"vcs.change.duration",
					"vcs.change.time_to_merge",
				),
			))
		})
	}
}

// TestScrapeCapturesTimestampPerRepository ensures that per-repository
// datapoints get a timestamp captured close to when each repository was
// processed, not a single timestamp captured at scrape start.
//
// We exercise this by injecting a monotonically increasing clock. With the
// buggy "capture once" behavior, every datapoint would carry the same
// timestamp. With the fix, the org-level vcs.repository.count datapoint and
// the per-repository vcs.contributor.count datapoint must have distinct
// timestamps.
func TestScrapeCapturesTimestampPerRepository(t *testing.T) {
	server := httptest.NewServer(MockServer(&responses{
		scrape: true,
		checkLoginResponse: loginResponse{
			checkLogin: checkLoginResponse{
				Organization: checkLoginOrganization{Login: "open-telemetry"},
			},
			responseCode: http.StatusOK,
		},
		repoResponse: repoResponse{
			repos: []getRepoDataBySearchSearchSearchResultItemConnection{
				{
					RepositoryCount: 1,
					Nodes: []SearchNode{
						&SearchNodeRepository{Name: "repo1"},
					},
					PageInfo: getRepoDataBySearchSearchSearchResultItemConnectionPageInfo{HasNextPage: false},
				},
			},
			responseCode: http.StatusOK,
		},
		prResponse: prResponse{
			prs: []getPullRequestDataRepositoryPullRequestsPullRequestConnection{
				{
					PageInfo: getPullRequestDataRepositoryPullRequestsPullRequestConnectionPageInfo{HasNextPage: false},
					Nodes:    []PullRequestNode{},
				},
			},
			responseCode: http.StatusOK,
		},
		mergedPRResponse: mergedPRResponse{responseCode: http.StatusOK},
		branchResponse: branchResponse{
			branches: []getBranchDataRepositoryRefsRefConnection{
				{
					TotalCount: 0,
					Nodes:      []BranchNode{},
					PageInfo:   getBranchDataRepositoryRefsRefConnectionPageInfo{HasNextPage: false},
				},
			},
			responseCode: http.StatusOK,
		},
		contribResponse: contribResponse{
			contribs: [][]*github.Contributor{
				{{ID: new(int64(1))}},
			},
			responseCode: http.StatusOK,
		},
	}))
	defer server.Close()

	cfg := &Config{MetricsBuilderConfig: metadata.NewDefaultMetricsBuilderConfig()}
	ghs := newGitHubScraper(receivertest.NewNopSettings(metadata.Type), cfg)
	ghs.cfg.GitHubOrg = "open-telemetry"
	ghs.cfg.ClientConfig.Endpoint = server.URL

	// Inject a monotonically increasing clock. Each call returns a timestamp
	// one second later than the previous, so different RecordVcs* call sites
	// reliably produce distinct timestamps without depending on wall-clock
	// resolution or goroutine scheduling.
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var ticks atomic.Int64
	ghs.now = func() time.Time {
		n := ticks.Add(1)
		return base.Add(time.Duration(n) * time.Second)
	}

	require.NoError(t, ghs.start(t.Context(), componenttest.NewNopHost()))

	actualMetrics, err := ghs.scrape(t.Context())
	require.NoError(t, err)

	// vcs.repository.count is org-level (recorded synchronously before the
	// per-repo goroutines launch). vcs.ref.count is recorded inside the
	// per-repo goroutine, so it must observe a later tick of the injected
	// clock if and only if `now` is captured per-repo rather than shared.
	repoCountTS := firstDatapointTimestamp(t, actualMetrics, "vcs.repository.count")
	refCountTS := firstDatapointTimestamp(t, actualMetrics, "vcs.ref.count")

	assert.True(t, refCountTS.After(repoCountTS),
		"per-repository timestamp must be captured after the org-level timestamp; "+
			"a shared scrape-start timestamp causes silent out-of-order rejection downstream; "+
			"got repo=%v ref=%v", repoCountTS, refCountTS)
}

func firstDatapointTimestamp(t *testing.T, m pmetric.Metrics, name string) time.Time {
	t.Helper()
	rms := m.ResourceMetrics()
	for i := 0; i < rms.Len(); i++ {
		sms := rms.At(i).ScopeMetrics()
		for j := 0; j < sms.Len(); j++ {
			ms := sms.At(j).Metrics()
			for k := 0; k < ms.Len(); k++ {
				mm := ms.At(k)
				if mm.Name() != name {
					continue
				}
				switch mm.Type() {
				case pmetric.MetricTypeGauge:
					require.Positive(t, mm.Gauge().DataPoints().Len(), "metric %q has no datapoints", name)
					return mm.Gauge().DataPoints().At(0).Timestamp().AsTime()
				case pmetric.MetricTypeSum:
					require.Positive(t, mm.Sum().DataPoints().Len(), "metric %q has no datapoints", name)
					return mm.Sum().DataPoints().At(0).Timestamp().AsTime()
				default:
					t.Fatalf("metric %q has unsupported type %v", name, mm.Type())
				}
			}
		}
	}
	t.Fatalf("metric %q not found in scrape output", name)
	return time.Time{}
}

func TestScrapeSkipsAPICallsForDisabledMetrics(t *testing.T) {
	disableAllMetrics := func(t *testing.T) metadata.MetricsBuilderConfig {
		t.Helper()
		mbc := metadata.NewDefaultMetricsBuilderConfig()
		v := reflect.ValueOf(&mbc.Metrics).Elem()
		for i := range v.NumField() {
			enabled := v.Field(i).FieldByName("Enabled")
			require.True(t, enabled.IsValid() && enabled.Kind() == reflect.Bool && enabled.CanSet(),
				"metadata.MetricsConfig.%s must have a settable Enabled bool field", v.Type().Field(i).Name)
			enabled.SetBool(false)
		}
		return mbc
	}

	testCases := []struct {
		name        string
		configure   func(*testing.T) metadata.MetricsBuilderConfig
		wantOps     map[string]int
		wantMetrics []string
	}{
		{
			name:      "default_config_skips_contributors",
			configure: func(*testing.T) metadata.MetricsBuilderConfig { return metadata.NewDefaultMetricsBuilderConfig() },
			wantOps: map[string]int{
				"checkLogin":               1,
				"getRepoDataBySearch":      1,
				"getBranchData":            1,
				"getCommitData":            1,
				"getPullRequestData":       1,
				"getMergedPullRequestData": 1,
			},
			wantMetrics: []string{
				"vcs.change.count",
				"vcs.change.duration",
				"vcs.change.time_to_approval",
				"vcs.change.time_to_merge",
				"vcs.ref.count",
				"vcs.ref.lines_delta",
				"vcs.ref.revisions_delta",
				"vcs.ref.time",
				"vcs.repository.count",
			},
		},
		{
			name: "only_vcs_change_count_enabled",
			configure: func(t *testing.T) metadata.MetricsBuilderConfig {
				mbc := disableAllMetrics(t)
				mbc.Metrics.VcsChangeCount.Enabled = true
				return mbc
			},
			wantOps: map[string]int{
				"checkLogin":               1,
				"getRepoDataBySearch":      1,
				"getPullRequestData":       1,
				"getMergedPullRequestData": 1,
			},
			wantMetrics: []string{"vcs.change.count"},
		},
		{
			name: "only_vcs_change_duration_enabled",
			configure: func(t *testing.T) metadata.MetricsBuilderConfig {
				mbc := disableAllMetrics(t)
				mbc.Metrics.VcsChangeDuration.Enabled = true
				return mbc
			},
			wantOps: map[string]int{
				"checkLogin":          1,
				"getRepoDataBySearch": 1,
				"getPullRequestData":  1,
			},
			wantMetrics: []string{"vcs.change.duration"},
		},
		{
			name: "only_vcs_change_time_to_approval_enabled",
			configure: func(t *testing.T) metadata.MetricsBuilderConfig {
				mbc := disableAllMetrics(t)
				mbc.Metrics.VcsChangeTimeToApproval.Enabled = true
				return mbc
			},
			wantOps: map[string]int{
				"checkLogin":          1,
				"getRepoDataBySearch": 1,
				"getPullRequestData":  1,
			},
			wantMetrics: []string{"vcs.change.time_to_approval"},
		},
		{
			name: "only_vcs_change_time_to_merge_enabled",
			configure: func(t *testing.T) metadata.MetricsBuilderConfig {
				mbc := disableAllMetrics(t)
				mbc.Metrics.VcsChangeTimeToMerge.Enabled = true
				return mbc
			},
			wantOps: map[string]int{
				"checkLogin":               1,
				"getRepoDataBySearch":      1,
				"getMergedPullRequestData": 1,
			},
			wantMetrics: []string{"vcs.change.time_to_merge"},
		},
		{
			name: "only_vcs_contributor_count_enabled",
			configure: func(t *testing.T) metadata.MetricsBuilderConfig {
				mbc := disableAllMetrics(t)
				mbc.Metrics.VcsContributorCount.Enabled = true
				return mbc
			},
			wantOps: map[string]int{
				"checkLogin":          1,
				"getRepoDataBySearch": 1,
				"contributors":        1,
			},
			wantMetrics: []string{"vcs.contributor.count"},
		},
		{
			name: "only_vcs_ref_count_enabled",
			configure: func(t *testing.T) metadata.MetricsBuilderConfig {
				mbc := disableAllMetrics(t)
				mbc.Metrics.VcsRefCount.Enabled = true
				return mbc
			},
			wantOps: map[string]int{
				"checkLogin":          1,
				"getRepoDataBySearch": 1,
				"getBranchData":       1,
			},
			wantMetrics: []string{"vcs.ref.count"},
		},
		{
			name: "only_vcs_ref_lines_delta_enabled",
			configure: func(t *testing.T) metadata.MetricsBuilderConfig {
				mbc := disableAllMetrics(t)
				mbc.Metrics.VcsRefLinesDelta.Enabled = true
				return mbc
			},
			wantOps: map[string]int{
				"checkLogin":          1,
				"getRepoDataBySearch": 1,
				"getBranchData":       1,
				"getCommitData":       1,
			},
			wantMetrics: []string{"vcs.ref.lines_delta"},
		},
		{
			name: "only_vcs_ref_revisions_delta_enabled",
			configure: func(t *testing.T) metadata.MetricsBuilderConfig {
				mbc := disableAllMetrics(t)
				mbc.Metrics.VcsRefRevisionsDelta.Enabled = true
				return mbc
			},
			wantOps: map[string]int{
				"checkLogin":          1,
				"getRepoDataBySearch": 1,
				"getBranchData":       1,
			},
			wantMetrics: []string{"vcs.ref.revisions_delta"},
		},
		{
			name: "only_vcs_ref_time_enabled",
			configure: func(t *testing.T) metadata.MetricsBuilderConfig {
				mbc := disableAllMetrics(t)
				mbc.Metrics.VcsRefTime.Enabled = true
				return mbc
			},
			wantOps: map[string]int{
				"checkLogin":          1,
				"getRepoDataBySearch": 1,
				"getBranchData":       1,
				"getCommitData":       1,
			},
			wantMetrics: []string{"vcs.ref.time"},
		},
		{
			name: "only_vcs_repository_count_enabled",
			configure: func(t *testing.T) metadata.MetricsBuilderConfig {
				mbc := disableAllMetrics(t)
				mbc.Metrics.VcsRepositoryCount.Enabled = true
				return mbc
			},
			wantOps: map[string]int{
				"checkLogin":          1,
				"getRepoDataBySearch": 1,
			},
			wantMetrics: []string{"vcs.repository.count"},
		},
		{
			name:        "all_metrics_disabled",
			configure:   disableAllMetrics,
			wantOps:     map[string]int{},
			wantMetrics: nil,
		},
	}

	// Ensure every metric defined in metadata.MetricsConfig has a dedicated
	// single-metric test case so newly added metrics cannot silently bypass
	// the needs* gating methods in github_scraper.go.
	t.Run("all_metadata_metrics_covered", func(t *testing.T) {
		covered := make(map[string]struct{})
		for _, tc := range testCases {
			if len(tc.wantMetrics) == 1 {
				covered[tc.wantMetrics[0]] = struct{}{}
			}
		}

		metricsType := reflect.TypeFor[metadata.MetricsConfig]()
		for i := range metricsType.NumField() {
			field := metricsType.Field(i)
			metricName := field.Tag.Get("mapstructure")
			require.NotEmpty(t, metricName, "metadata.MetricsConfig.%s is missing a mapstructure tag", field.Name)
			assert.Contains(t, covered, metricName,
				"metric %q (metadata.MetricsConfig.%s) is missing a single-metric test case in TestScrapeSkipsAPICallsForDisabledMetrics; "+
					"update the relevant needs* method(s) in github_scraper.go and add a single-metric case verifying its API calls and emitted output",
				metricName, field.Name)
		}
	})

	now := time.Now().UTC()

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			mockMux := MockServer(&responses{
				scrape: true,
				checkLoginResponse: loginResponse{
					checkLogin: checkLoginResponse{
						Organization: checkLoginOrganization{Login: "open-telemetry"},
					},
					responseCode: http.StatusOK,
				},
				repoResponse: repoResponse{
					repos: []getRepoDataBySearchSearchSearchResultItemConnection{
						{
							RepositoryCount: 1,
							Nodes: []SearchNode{
								&SearchNodeRepository{
									Name:             "repo1",
									DefaultBranchRef: SearchNodeDefaultBranchRef{Name: "main"},
								},
							},
							PageInfo: getRepoDataBySearchSearchSearchResultItemConnectionPageInfo{HasNextPage: false},
						},
					},
					responseCode: http.StatusOK,
				},
				branchResponse: branchResponse{
					branches: []getBranchDataRepositoryRefsRefConnection{
						{
							TotalCount: 2,
							Nodes: []BranchNode{
								{
									Name:       "feature",
									Repository: BranchNodeRepository{Name: "repo1", DefaultBranchRef: BranchNodeRepositoryDefaultBranchRef{Name: "main"}},
									Compare:    BranchNodeCompareComparison{AheadBy: 0, BehindBy: 1},
								},
							},
							PageInfo: getBranchDataRepositoryRefsRefConnectionPageInfo{HasNextPage: false},
						},
					},
					responseCode: http.StatusOK,
				},
				commitResponse: commitResponse{
					commits: []BranchHistoryTargetCommit{
						{
							History: BranchHistoryTargetCommitHistoryCommitHistoryConnection{
								Nodes: []CommitNode{
									{
										CommittedDate: now.AddDate(0, 0, -1),
										Additions:     10,
										Deletions:     5,
									},
								},
							},
						},
					},
					responseCode: http.StatusOK,
				},
				prResponse: prResponse{
					prs: []getPullRequestDataRepositoryPullRequestsPullRequestConnection{
						{
							PageInfo: getPullRequestDataRepositoryPullRequestsPullRequestConnectionPageInfo{HasNextPage: false},
							Nodes: []PullRequestNode{
								{
									CreatedAt:   now.Add(-2 * time.Hour),
									Merged:      false,
									HeadRefName: "feature",
									Reviews: PullRequestNodeReviewsPullRequestReviewConnection{
										TotalCount: 1,
										Nodes: []PullRequestNodeReviewsPullRequestReviewConnectionNodesPullRequestReview{
											{CreatedAt: now.Add(-time.Hour)},
										},
									},
								},
							},
						},
					},
					responseCode: http.StatusOK,
				},
				mergedPRResponse: mergedPRResponse{
					prs: []getMergedPullRequestDataRepositoryPullRequestsPullRequestConnection{
						{
							PageInfo: getMergedPullRequestDataRepositoryPullRequestsPullRequestConnectionPageInfo{HasPreviousPage: false},
							Nodes: []MergedPullRequestNode{
								{
									CreatedAt:   now.Add(-3 * time.Hour),
									Merged:      true,
									MergedAt:    now.Add(-time.Hour),
									HeadRefName: "merged-feature",
								},
							},
						},
					},
					responseCode: http.StatusOK,
				},
				contribResponse: contribResponse{
					contribs:     [][]*github.Contributor{{{ID: new(int64(1))}}},
					responseCode: http.StatusOK,
				},
			})

			var mu sync.Mutex
			gotOps := make(map[string]int)

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/graphql" {
					body, err := io.ReadAll(r.Body)
					if !assert.NoError(t, err) {
						http.Error(w, err.Error(), http.StatusInternalServerError)
						return
					}
					r.Body = io.NopCloser(bytes.NewReader(body))

					var reqBody graphql.Request
					if err := json.Unmarshal(body, &reqBody); err == nil && reqBody.OpName != "" {
						mu.Lock()
						gotOps[reqBody.OpName]++
						mu.Unlock()
					}
				} else if strings.HasSuffix(r.URL.Path, "/contributors") {
					mu.Lock()
					gotOps["contributors"]++
					mu.Unlock()
				}
				mockMux.ServeHTTP(w, r)
			}))
			defer server.Close()

			cfg := &Config{
				MetricsBuilderConfig: tc.configure(t),
				MergedPRLookbackDays: 30,
			}
			ghs := newGitHubScraper(receivertest.NewNopSettings(metadata.Type), cfg)
			ghs.cfg.GitHubOrg = "open-telemetry"
			ghs.cfg.ClientConfig.Endpoint = server.URL

			require.NoError(t, ghs.start(t.Context(), componenttest.NewNopHost()))

			metrics, err := ghs.scrape(t.Context())
			require.NoError(t, err)

			assert.Equal(t, tc.wantOps, gotOps)

			var gotMetrics []string
			for i := 0; i < metrics.ResourceMetrics().Len(); i++ {
				sms := metrics.ResourceMetrics().At(i).ScopeMetrics()
				for j := 0; j < sms.Len(); j++ {
					ms := sms.At(j).Metrics()
					for k := 0; k < ms.Len(); k++ {
						gotMetrics = append(gotMetrics, ms.At(k).Name())
					}
				}
			}
			assert.ElementsMatch(t, tc.wantMetrics, gotMetrics)
		})
	}
}
