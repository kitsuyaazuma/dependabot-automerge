package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
)

func TestGitHubAPIRequestErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		statusCode  int
		body        string
		wantErrPart string
	}{
		{
			name:        "json api error message",
			statusCode:  http.StatusForbidden,
			body:        `{"message":"resource not accessible"}`,
			wantErrPart: "http 403: resource not accessible",
		},
		{
			name:        "non-json gateway error falls back to status text",
			statusCode:  http.StatusBadGateway,
			body:        "<html>502 Bad Gateway</html>",
			wantErrPart: "http 502: Bad Gateway",
		},
		{
			name:        "invalid json on success response",
			statusCode:  http.StatusOK,
			body:        "{invalid",
			wantErrPart: "decode github response",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(tt.statusCode)
					_, _ = w.Write([]byte(tt.body))
				}))
				defer server.Close()

				api := &githubAPI{
					baseURL:    server.URL,
					repository: "example-org/repo",
					token:      "test-token",
					http:       server.Client(),
				}

				var out map[string]any
				err := api.get(t.Context(), "/pulls", nil, &out)
				if err == nil {
					t.Fatalf("get() error = nil, want substring %q", tt.wantErrPart)
				}
				if !strings.Contains(err.Error(), tt.wantErrPart) {
					t.Errorf("get() error = %q, want substring %q", err.Error(), tt.wantErrPart)
				}
			})
		})
	}
}

func TestListPaginationAndQuerySafety(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Query().Get("page") {
			case "1":
				batch := make([]int, pageSize)
				for i := range pageSize {
					batch[i] = i + 1
				}
				_ = json.NewEncoder(w).Encode(batch)
			case "2":
				_ = json.NewEncoder(w).Encode([]int{101, 102})
			default:
				t.Errorf("unexpected page query: %s", r.URL.RawQuery)
				http.NotFound(w, r)
			}
		}))
		defer server.Close()

		api := &githubAPI{
			baseURL:    server.URL,
			repository: "example-org/repo",
			token:      "test-token",
			http:       server.Client(),
		}

		callerQuery := url.Values{"state": {"open"}}
		items, err := list[int](t.Context(), api, "/items", callerQuery)
		if err != nil {
			t.Fatalf("list() unexpected error: %v", err)
		}
		if len(items) != pageSize+2 {
			t.Fatalf("len(items) = %d, want %d", len(items), pageSize+2)
		}
		if callerQuery.Has("page") || callerQuery.Has("per_page") {
			t.Errorf("list() mutated caller query: %v", callerQuery)
		}
	})
}

func TestGitHubAPIDefaultBranch(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		statusCode  int
		body        string
		wantBranch  string
		wantErrPart string
	}{
		{
			name:       "returns repository default branch",
			statusCode: http.StatusOK,
			body:       `{"default_branch":"main"}`,
			wantBranch: "main",
		},
		{
			name:        "missing default branch returns error",
			statusCode:  http.StatusOK,
			body:        `{}`,
			wantErrPart: "missing repository default branch",
		},
		{
			name:        "not found returns api error",
			statusCode:  http.StatusNotFound,
			body:        `{"message":"Not Found"}`,
			wantErrPart: "http 404: Not Found",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path != "/repos/example-org/repo" {
						t.Errorf("unexpected path: %s", r.URL.Path)
						http.NotFound(w, r)
						return
					}
					w.WriteHeader(tt.statusCode)
					_, _ = w.Write([]byte(tt.body))
				}))
				defer server.Close()

				api := &githubAPI{
					baseURL:    server.URL,
					repository: "example-org/repo",
					token:      "test-token",
					http:       server.Client(),
				}

				got, err := api.defaultBranch(t.Context())
				if tt.wantErrPart != "" {
					if err == nil {
						t.Fatalf("defaultBranch() error = nil, want substring %q", tt.wantErrPart)
					}
					if !strings.Contains(err.Error(), tt.wantErrPart) {
						t.Errorf("defaultBranch() error = %q, want substring %q", err.Error(), tt.wantErrPart)
					}
					return
				}
				if err != nil {
					t.Fatalf("defaultBranch() unexpected error: %v", err)
				}
				if got != tt.wantBranch {
					t.Errorf("defaultBranch() = %q, want %q", got, tt.wantBranch)
				}
			})
		})
	}
}

func TestGitHubAPICheckRunsPagination(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const headSHA = "1111111111111111111111111111111111111111"
		server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if got := r.URL.Query().Get("filter"); got != "latest" {
				t.Errorf("filter = %q, want latest", got)
			}
			switch r.URL.Query().Get("page") {
			case "1":
				batch := make([]checkRun, pageSize)
				for i := range pageSize {
					batch[i] = checkRun{Name: "check", HeadSHA: headSHA, Status: "completed", Conclusion: "success"}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"check_runs": batch})
			case "2":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"check_runs": []checkRun{
						{Name: "final", HeadSHA: headSHA, Status: "completed", Conclusion: "success"},
					},
				})
			default:
				t.Errorf("unexpected page: %s", r.URL.RawQuery)
				http.NotFound(w, r)
			}
		}))
		defer server.Close()

		api := &githubAPI{
			baseURL:    server.URL,
			repository: "example-org/repo",
			token:      "test-token",
			http:       server.Client(),
		}

		runs, err := api.checkRuns(t.Context(), headSHA)
		if err != nil {
			t.Fatalf("checkRuns() unexpected error: %v", err)
		}
		if len(runs) != pageSize+1 {
			t.Fatalf("len(runs) = %d, want %d", len(runs), pageSize+1)
		}
	})
}

func TestGitHubAPIRequiredStatusChecks(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/repos/example-org/repo/rules/branches/release/v1" {
				t.Errorf("unexpected path: %s", r.URL.Path)
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"type":       "pull_request",
					"parameters": map[string]any{"required_approving_review_count": 1},
				},
				{
					"type": "required_status_checks",
					"parameters": map[string]any{
						"required_status_checks": []map[string]any{
							{"context": "test", "integration_id": 15368},
							{"context": ""},
						},
					},
				},
				{
					"type": "required_status_checks",
					"parameters": map[string]any{
						"required_status_checks": []map[string]any{
							{"context": "lint"},
						},
					},
				},
			})
		}))
		defer server.Close()

		api := &githubAPI{
			baseURL:    server.URL,
			repository: "example-org/repo",
			token:      "test-token",
			http:       server.Client(),
		}

		checks, err := api.requiredStatusChecks(t.Context(), "release/v1")
		if err != nil {
			t.Fatalf("requiredStatusChecks() unexpected error: %v", err)
		}
		if len(checks) != 2 {
			t.Fatalf("len(checks) = %d, want 2", len(checks))
		}
		if checks[0].Context != "test" || checks[0].IntegrationID == nil || *checks[0].IntegrationID != 15368 {
			t.Errorf("checks[0] = %+v, want context=test integration_id=15368", checks[0])
		}
		if checks[1].Context != "lint" || checks[1].IntegrationID != nil {
			t.Errorf("checks[1] = %+v, want context=lint integration_id=nil", checks[1])
		}
	})
}

func TestGitHubAPIMerge(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		putResponse   mergeResult
		pollResponses []mergeResult
		wantErrPart   string
		wantTimeout   bool
	}{
		{
			name:        "immediate merged status",
			putResponse: mergeResult{Status: "merged"},
		},
		{
			name: "pending then merged after two polls",
			putResponse: mergeResult{
				Status: "pending",
				Details: struct {
					UUID    string `json:"uuid"`
					Message string `json:"message"`
				}{UUID: "req-1"},
			},
			pollResponses: []mergeResult{
				{Status: "pending"},
				{Status: "merged"},
			},
		},
		{
			name:        "pending without request uuid",
			putResponse: mergeResult{Status: "pending"},
			wantErrPart: "without request id",
		},
		{
			name: "failed merge with message",
			putResponse: mergeResult{
				Status: "failed",
				Details: struct {
					UUID    string `json:"uuid"`
					Message string `json:"message"`
				}{Message: "branch protection failed"},
			},
			wantErrPart: `github merge returned "failed": branch protection failed`,
		},
		{
			name:        "failed merge without message",
			putResponse: mergeResult{Status: "failed"},
			wantErrPart: `github merge returned "failed"`,
		},
		{
			name: "pending merge times out deterministically",
			putResponse: mergeResult{
				Status: "pending",
				Details: struct {
					UUID    string `json:"uuid"`
					Message string `json:"message"`
				}{UUID: "req-timeout"},
			},
			wantErrPart: "wait for merge result",
			wantTimeout: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				var pollIndex atomic.Int32
				server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.Method {
					case http.MethodPut:
						w.WriteHeader(http.StatusAccepted)
						_ = json.NewEncoder(w).Encode(tt.putResponse)
					case http.MethodGet:
						if len(tt.pollResponses) == 0 {
							_ = json.NewEncoder(w).Encode(mergeResult{Status: "pending"})
							return
						}
						idx := int(pollIndex.Add(1)) - 1
						if idx >= len(tt.pollResponses) {
							idx = len(tt.pollResponses) - 1
						}
						_ = json.NewEncoder(w).Encode(tt.pollResponses[idx])
					default:
						http.NotFound(w, r)
					}
				}))
				defer server.Close()

				api := &githubAPI{
					baseURL:    server.URL,
					repository: "example-org/repo",
					token:      "test-token",
					http:       server.Client(),
				}
				candidate := mergeCandidate{
					number:  42,
					headSHA: "1111111111111111111111111111111111111111",
				}

				err := api.merge(t.Context(), candidate, "squash")
				if tt.wantErrPart == "" {
					if err != nil {
						t.Fatalf("merge() unexpected error: %v", err)
					}
					return
				}
				if err == nil {
					t.Fatalf("merge() error = nil, want substring %q", tt.wantErrPart)
				}
				if !strings.Contains(err.Error(), tt.wantErrPart) {
					t.Errorf("merge() error = %q, want substring %q", err.Error(), tt.wantErrPart)
				}
				if tt.wantTimeout && !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("merge() error = %v, want context.DeadlineExceeded", err)
				}
			})
		})
	}
}
