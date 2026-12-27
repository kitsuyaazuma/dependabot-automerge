package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
)

func TestRunCLI(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		args           []string
		env            map[string]string
		wantExitCode   int
		wantStderrPart string
	}{
		{
			name:           "unexpected positional argument returns usage error",
			args:           []string{"extra"},
			env:            map[string]string{},
			wantExitCode:   exitUsageError,
			wantStderrPart: "usage: dependabot-automerge",
		},
		{
			name:           "missing config returns general error",
			args:           []string{},
			env:            map[string]string{},
			wantExitCode:   exitError,
			wantStderrPart: "GH_TOKEN",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer
			got := runCLI(
				tt.args,
				func(key string) string { return tt.env[key] },
				&stdout,
				&stderr,
			)
			if got != tt.wantExitCode {
				t.Errorf("runCLI exit code = %d, want %d", got, tt.wantExitCode)
			}
			if !strings.Contains(stderr.String(), tt.wantStderrPart) {
				t.Errorf("stderr = %q, want substring %q", stderr.String(), tt.wantStderrPart)
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", stdout.String())
			}
		})
	}
}

func TestParseConfig(t *testing.T) {
	t.Parallel()

	baseEnv := func() map[string]string {
		return map[string]string{
			"GH_TOKEN":          "test-token",
			"GITHUB_REPOSITORY": "example-org/caller-repo",
			"GITHUB_REF_NAME":   "main",
			"DEPENDABOT_AUTOMERGE_ALLOWED_UPDATE_TYPES": "minor\npatch",
		}
	}

	tests := []struct {
		name              string
		mutate            func(map[string]string)
		wantErrPart       string
		wantRepositories  []string
		wantResolveBranch bool
		wantCheckMode     checkMode
		wantWorkflows     []string
		wantMethod        string
		wantGroups        []string
		wantTypes         []string
	}{
		{
			name:             "valid config defaults to all checks and squash",
			wantRepositories: []string{"example-org/caller-repo"},
			wantCheckMode:    checkModeAll,
			wantMethod:       "squash",
			wantTypes:        []string{"version-update:semver-minor", "version-update:semver-patch"},
		},
		{
			name: "single explicit repository does not require GITHUB_REPOSITORY or GITHUB_REF_NAME",
			mutate: func(env map[string]string) {
				delete(env, "GITHUB_REPOSITORY")
				delete(env, "GITHUB_REF_NAME")
				env["DEPENDABOT_AUTOMERGE_REPOSITORIES"] = "example-org/target-repo"
			},
			wantRepositories:  []string{"example-org/target-repo"},
			wantResolveBranch: true,
			wantCheckMode:     checkModeAll,
			wantMethod:        "squash",
			wantTypes:         []string{"version-update:semver-minor", "version-update:semver-patch"},
		},
		{
			name: "multiple repositories separated by spaces and newlines are deduplicated in order",
			mutate: func(env map[string]string) {
				env["DEPENDABOT_AUTOMERGE_REPOSITORIES"] = "example-org/repo-a example-org/.github\nexample-org/repo-a\nexample-org/my_repo.v2"
			},
			wantRepositories:  []string{"example-org/repo-a", "example-org/.github", "example-org/my_repo.v2"},
			wantResolveBranch: true,
			wantCheckMode:     checkModeAll,
			wantMethod:        "squash",
			wantTypes:         []string{"version-update:semver-minor", "version-update:semver-patch"},
		},
		{
			name: "whitespace-only repositories falls back to GITHUB_REPOSITORY",
			mutate: func(env map[string]string) {
				env["DEPENDABOT_AUTOMERGE_REPOSITORIES"] = "  \n\t "
			},
			wantRepositories: []string{"example-org/caller-repo"},
			wantCheckMode:    checkModeAll,
			wantMethod:       "squash",
			wantTypes:        []string{"version-update:semver-minor", "version-update:semver-patch"},
		},
		{
			name: "explicit all checks mode",
			mutate: func(env map[string]string) {
				env["DEPENDABOT_AUTOMERGE_CHECKS"] = "all"
			},
			wantRepositories: []string{"example-org/caller-repo"},
			wantCheckMode:    checkModeAll,
			wantMethod:       "squash",
			wantTypes:        []string{"version-update:semver-minor", "version-update:semver-patch"},
		},
		{
			name: "required checks mode",
			mutate: func(env map[string]string) {
				env["DEPENDABOT_AUTOMERGE_CHECKS"] = "required"
			},
			wantRepositories: []string{"example-org/caller-repo"},
			wantCheckMode:    checkModeRequired,
			wantMethod:       "squash",
			wantTypes:        []string{"version-update:semver-minor", "version-update:semver-patch"},
		},
		{
			name: "none checks mode",
			mutate: func(env map[string]string) {
				env["DEPENDABOT_AUTOMERGE_CHECKS"] = "none"
			},
			wantRepositories: []string{"example-org/caller-repo"},
			wantCheckMode:    checkModeNone,
			wantMethod:       "squash",
			wantTypes:        []string{"version-update:semver-minor", "version-update:semver-patch"},
		},
		{
			name: "workflow filenames with explicit merge method and groups",
			mutate: func(env map[string]string) {
				env["DEPENDABOT_AUTOMERGE_CHECKS"] = "ci.yaml\npr.yml"
				env["DEPENDABOT_AUTOMERGE_MERGE_METHOD"] = "rebase"
				env["DEPENDABOT_AUTOMERGE_ALLOWED_GROUPS"] = "gomod\nactions"
				env["DEPENDABOT_AUTOMERGE_ALLOWED_UPDATE_TYPES"] = "major minor patch"
			},
			wantRepositories: []string{"example-org/caller-repo"},
			wantCheckMode:    checkModeWorkflows,
			wantWorkflows:    []string{"ci.yaml", "pr.yml"},
			wantMethod:       "rebase",
			wantGroups:       []string{"gomod", "actions"},
			wantTypes: []string{
				"version-update:semver-major",
				"version-update:semver-minor",
				"version-update:semver-patch",
			},
		},
		{
			name:        "missing token",
			mutate:      func(env map[string]string) { delete(env, "GH_TOKEN") },
			wantErrPart: "GH_TOKEN",
		},
		{
			name:        "invalid repository format",
			mutate:      func(env map[string]string) { env["GITHUB_REPOSITORY"] = "not-a-repo" },
			wantErrPart: "GITHUB_REPOSITORY",
		},
		{
			name:        "path traversal in GITHUB_REPOSITORY is rejected",
			mutate:      func(env map[string]string) { env["GITHUB_REPOSITORY"] = "example-org/.." },
			wantErrPart: "GITHUB_REPOSITORY",
		},
		{
			name:        "invalid repository without slash in repositories input",
			mutate:      func(env map[string]string) { env["DEPENDABOT_AUTOMERGE_REPOSITORIES"] = "not-a-repo" },
			wantErrPart: "DEPENDABOT_AUTOMERGE_REPOSITORIES",
		},
		{
			name:        "invalid repository with missing owner in repositories input",
			mutate:      func(env map[string]string) { env["DEPENDABOT_AUTOMERGE_REPOSITORIES"] = "/repo" },
			wantErrPart: "DEPENDABOT_AUTOMERGE_REPOSITORIES",
		},
		{
			name:        "invalid repository with missing name in repositories input",
			mutate:      func(env map[string]string) { env["DEPENDABOT_AUTOMERGE_REPOSITORIES"] = "example-org/" },
			wantErrPart: "DEPENDABOT_AUTOMERGE_REPOSITORIES",
		},
		{
			name:        "invalid repository with extra slash in repositories input",
			mutate:      func(env map[string]string) { env["DEPENDABOT_AUTOMERGE_REPOSITORIES"] = "example-org/repo/extra" },
			wantErrPart: "DEPENDABOT_AUTOMERGE_REPOSITORIES",
		},
		{
			name:        "dot repository name in repositories input is rejected",
			mutate:      func(env map[string]string) { env["DEPENDABOT_AUTOMERGE_REPOSITORIES"] = "example-org/." },
			wantErrPart: "DEPENDABOT_AUTOMERGE_REPOSITORIES",
		},
		{
			name:        "path traversal repository name in repositories input is rejected",
			mutate:      func(env map[string]string) { env["DEPENDABOT_AUTOMERGE_REPOSITORIES"] = "example-org/.." },
			wantErrPart: "DEPENDABOT_AUTOMERGE_REPOSITORIES",
		},
		{
			name: "comma-separated repositories input is rejected",
			mutate: func(env map[string]string) {
				env["DEPENDABOT_AUTOMERGE_REPOSITORIES"] = "example-org/repo-a,example-org/repo-b"
			},
			wantErrPart: "DEPENDABOT_AUTOMERGE_REPOSITORIES",
		},
		{
			name: "invalid entry after valid entry in repositories input is rejected",
			mutate: func(env map[string]string) {
				env["DEPENDABOT_AUTOMERGE_REPOSITORIES"] = "example-org/repo-a invalid"
			},
			wantErrPart: "DEPENDABOT_AUTOMERGE_REPOSITORIES",
		},
		{
			name:        "missing ref name",
			mutate:      func(env map[string]string) { delete(env, "GITHUB_REF_NAME") },
			wantErrPart: "GITHUB_REF_NAME",
		},
		{
			name:        "invalid workflow filename with path separator",
			mutate:      func(env map[string]string) { env["DEPENDABOT_AUTOMERGE_CHECKS"] = "../ci.yaml" },
			wantErrPart: "DEPENDABOT_AUTOMERGE_CHECKS",
		},
		{
			name:        "mixing keyword with workflow filename is rejected",
			mutate:      func(env map[string]string) { env["DEPENDABOT_AUTOMERGE_CHECKS"] = "all ci.yaml" },
			wantErrPart: "DEPENDABOT_AUTOMERGE_CHECKS",
		},
		{
			name:        "unknown checks keyword is rejected",
			mutate:      func(env map[string]string) { env["DEPENDABOT_AUTOMERGE_CHECKS"] = "some" },
			wantErrPart: "DEPENDABOT_AUTOMERGE_CHECKS",
		},
		{
			name:        "invalid merge method",
			mutate:      func(env map[string]string) { env["DEPENDABOT_AUTOMERGE_MERGE_METHOD"] = "fast-forward" },
			wantErrPart: "DEPENDABOT_AUTOMERGE_MERGE_METHOD",
		},
		{
			name:        "missing update types",
			mutate:      func(env map[string]string) { delete(env, "DEPENDABOT_AUTOMERGE_ALLOWED_UPDATE_TYPES") },
			wantErrPart: "DEPENDABOT_AUTOMERGE_ALLOWED_UPDATE_TYPES",
		},
		{
			name:        "invalid update type",
			mutate:      func(env map[string]string) { env["DEPENDABOT_AUTOMERGE_ALLOWED_UPDATE_TYPES"] = "security" },
			wantErrPart: "invalid update type",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			env := baseEnv()
			if tt.mutate != nil {
				tt.mutate(env)
			}

			cfg, err := parseConfig(func(key string) string { return env[key] })
			if tt.wantErrPart != "" {
				if err == nil {
					t.Fatalf("parseConfig() error = nil, want substring %q", tt.wantErrPart)
				}
				if !strings.Contains(err.Error(), tt.wantErrPart) {
					t.Errorf("parseConfig() error = %q, want substring %q", err.Error(), tt.wantErrPart)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseConfig() unexpected error: %v", err)
			}
			if !slices.Equal(cfg.repositories, tt.wantRepositories) {
				t.Errorf("repositories = %v, want %v", cfg.repositories, tt.wantRepositories)
			}
			if cfg.resolveDefaultBranch != tt.wantResolveBranch {
				t.Errorf("resolveDefaultBranch = %v, want %v", cfg.resolveDefaultBranch, tt.wantResolveBranch)
			}
			if cfg.policy.checkMode != tt.wantCheckMode {
				t.Errorf("checkMode = %d, want %d", cfg.policy.checkMode, tt.wantCheckMode)
			}
			if !slices.Equal(cfg.policy.workflows, tt.wantWorkflows) {
				t.Errorf("workflows = %v, want %v", cfg.policy.workflows, tt.wantWorkflows)
			}
			if cfg.policy.mergeMethod != tt.wantMethod {
				t.Errorf("mergeMethod = %q, want %q", cfg.policy.mergeMethod, tt.wantMethod)
			}
			if !slices.Equal(cfg.policy.allowedGroups, tt.wantGroups) {
				t.Errorf("allowedGroups = %v, want %v", cfg.policy.allowedGroups, tt.wantGroups)
			}
			if !slices.Equal(cfg.policy.allowedUpdateTypes, tt.wantTypes) {
				t.Errorf("allowedUpdateTypes = %v, want %v", cfg.policy.allowedUpdateTypes, tt.wantTypes)
			}
		})
	}
}

func TestAutomergerRun(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		ciConclusion  string
		prConclusion  string
		staleChecks   bool
		oldCommitList bool
		humanCommit   bool
		unsigned      bool
		updateType    string
		noMetadata    bool
		badMetadata   bool
		manualUpdates bool
		mergeMethod   string
		allowedGroups []string
		allowMajor    bool
		missingGroup  bool
		draftPR       bool
		forkPR        bool
		wantMerge     bool
	}{
		{name: "green checks merge grouped patch and v0 minor updates", mergeMethod: "squash", wantMerge: true},
		{name: "merge with a merge commit", mergeMethod: "merge", wantMerge: true},
		{name: "merge with rebase", mergeMethod: "rebase", wantMerge: true},
		{name: "merge an allowed group", allowedGroups: []string{"actions", "gomod"}, mergeMethod: "squash", wantMerge: true},
		{name: "skip a group outside the list", allowedGroups: []string{"gomod-security"}, manualUpdates: true},
		{name: "skip if an update has no group", allowedGroups: []string{"gomod"}, missingGroup: true, manualUpdates: true},
		{name: "merge without group metadata if no groups are set", missingGroup: true, mergeMethod: "squash", wantMerge: true},
		{
			name:          "skip a major update in an allowed group",
			updateType:    "version-update:semver-major",
			allowedGroups: []string{"gomod"},
			manualUpdates: true,
		},
		{name: "unknown update type needs review", updateType: "unknown", manualUpdates: true},
		{
			name:          "merge when major and patch are allowed",
			updateType:    "version-update:semver-major",
			allowedGroups: []string{"gomod"},
			allowMajor:    true,
			mergeMethod:   "squash",
			wantMerge:     true,
		},
		{name: "missing update metadata needs review", noMetadata: true, manualUpdates: true},
		{name: "malformed update metadata needs review", badMetadata: true, manualUpdates: true},
		{name: "failing ci prevents merge", ciConclusion: "failure"},
		{name: "pr checks still pending", prConclusion: "pending"},
		{name: "checks for an older pr head do not count", staleChecks: true},
		{name: "commit list no longer matches the tested pr", oldCommitList: true},
		{name: "maintainer changes need review", humanCommit: true},
		{name: "unsigned bot commit needs review", unsigned: true},
		{name: "draft dependabot pr is ignored", draftPR: true},
		{name: "fork pr is ignored", forkPR: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				const (
					repository = "example-org/caller-repo"
					baseBranch = "trunk"
					headSHA    = "1111111111111111111111111111111111111111"
					mergeSHA   = "2222222222222222222222222222222222222222"
					staleSHA   = "3333333333333333333333333333333333333333"
					branch     = "dependabot/go_modules/gomod-test"
					ciWorkflow = "build.yml"
					prWorkflow = "pull-request.yaml"
				)
				var mergeRequests atomic.Int32
				updateType := tt.updateType
				if updateType == "" {
					updateType = "version-update:semver-minor"
				}
				message := fmt.Sprintf(`build: bump the gomod group with 2 updates

---
updated-dependencies:
- dependency-name: github.com/example/first
  dependency-version: 1.2.4
  update-type: version-update:semver-patch
  dependency-group: gomod
- dependency-name: github.com/example/second
  dependency-version: 0.3.0
  update-type: %s
  dependency-group: gomod
...

Signed-off-by: dependabot[bot] <support@github.com>
`, updateType)
				if tt.noMetadata {
					message = "build: bump the gomod group with 2 updates"
				}
				if tt.badMetadata {
					message = strings.Replace(message, "updated-dependencies:", "updated-dependencies: [", 1)
				}
				if tt.missingGroup {
					message = strings.Replace(message, "  dependency-group: gomod\n", "", 1)
				}

				headRepo := repository
				if tt.forkPR {
					headRepo = "fork-user/caller-repo"
				}
				repoPath := "/repos/" + repository
				pr := map[string]any{
					"number": 21, "state": "open", "draft": tt.draftPR,
					"user": map[string]any{"id": dependabotID},
					"base": map[string]any{"ref": baseBranch},
					"head": map[string]any{
						"ref": branch, "sha": headSHA,
						"repo": map[string]any{"full_name": headRepo},
					},
					"merge_commit_sha": mergeSHA, "commits": 1,
				}

				server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					path := strings.TrimPrefix(r.URL.Path, repoPath)
					if r.Header.Get("Authorization") != "Bearer test-token" || path == r.URL.Path {
						t.Errorf("unexpected API authentication or repository: %s", r.URL.Path)
						http.Error(w, "bad request", http.StatusBadRequest)
						return
					}
					var response any
					switch {
					case path == "/pulls":
						if got := r.URL.Query().Get("base"); got != baseBranch {
							t.Errorf("list pull requests targeting %q, want %q", got, baseBranch)
						}
						response = []any{pr}
					case path == "/pulls/21":
						response = pr
					case strings.HasPrefix(path, "/actions/workflows/"):
						if q := r.URL.Query(); q.Get("head_sha") != headSHA || q.Get("event") != "pull_request" {
							t.Errorf("workflow must be queried for the current PR head SHA: %s", r.URL)
						}
						sha := headSHA
						if tt.staleChecks {
							sha = staleSHA
						}
						status, conclusion := "completed", "success"
						if path != "/actions/workflows/"+ciWorkflow+"/runs" && path != "/actions/workflows/"+prWorkflow+"/runs" {
							t.Errorf("unexpected workflow path: %s", path)
						}
						if path == "/actions/workflows/"+ciWorkflow+"/runs" && tt.ciConclusion != "" {
							conclusion = tt.ciConclusion
						}
						if path == "/actions/workflows/"+prWorkflow+"/runs" && tt.prConclusion != "" {
							status, conclusion = "in_progress", "success"
						}
						response = map[string]any{"workflow_runs": []any{
							map[string]any{"head_sha": sha, "status": status, "conclusion": conclusion},
						}}
					case path == "/pulls/21/commits":
						author := dependabotID
						if tt.humanCommit {
							author = 123
						}
						sha := headSHA
						if tt.oldCommitList {
							sha = staleSHA
						}
						response = []any{map[string]any{
							"sha": sha, "author": map[string]any{"id": author},
							"committer": map[string]any{"id": webFlowID},
							"commit": map[string]any{
								"verification": map[string]any{"verified": !tt.unsigned},
								"message":      message,
							},
						}}
					case path == "/pulls/21/merge-async" && r.Method == http.MethodPut:
						mergeRequests.Add(1)
						var body map[string]any
						if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
							t.Errorf("decode merge request: %v", err)
						}
						if body["sha"] != headSHA || body["merge_method"] != tt.mergeMethod ||
							body["bypass_rules"] != true || body["merge_action"] != "direct_merge" {
							t.Errorf("unexpected merge request: %v", body)
						}
						w.WriteHeader(http.StatusAccepted)
						response = map[string]any{"status": "pending", "details": map[string]any{"uuid": "test-id"}}
					case path == "/pulls/21/merge-async/test-id" && r.Method == http.MethodGet:
						response = map[string]any{"status": "merged"}
					default:
						t.Errorf("unexpected request: %s %s", r.Method, r.URL)
						http.NotFound(w, r)
						return
					}
					if err := json.NewEncoder(w).Encode(response); err != nil {
						t.Errorf("encode mock response: %v", err)
					}
				}))
				defer server.Close()

				var out bytes.Buffer
				policy := mergePolicy{
					baseBranch:         baseBranch,
					checkMode:          checkModeWorkflows,
					workflows:          []string{ciWorkflow, prWorkflow},
					mergeMethod:        tt.mergeMethod,
					allowedGroups:      tt.allowedGroups,
					allowedUpdateTypes: []string{"version-update:semver-minor", "version-update:semver-patch"},
				}
				if tt.allowMajor {
					policy.allowedUpdateTypes = append(policy.allowedUpdateTypes, "version-update:semver-major")
				}

				merger := automerger{
					api: &githubAPI{
						baseURL:    server.URL,
						repository: repository,
						token:      "test-token",
						http:       server.Client(),
					},
					policy: policy,
					out:    &out,
				}
				if err := merger.run(t.Context()); err != nil {
					t.Fatal(err)
				}
				var want int32
				if tt.wantMerge {
					want = 1
				}
				if got := mergeRequests.Load(); got != want {
					t.Errorf("merge requests = %d, want %d", got, want)
				}
				if tt.manualUpdates && !strings.Contains(out.String(), "dependency updates require manual review") {
					t.Errorf("expected an update review message, got %q", out.String())
				}
			})
		})
	}
}

func TestAutomergerCheckModes(t *testing.T) {
	t.Parallel()

	const (
		repository = "example-org/caller-repo"
		baseBranch = "main"
		headSHA    = "1111111111111111111111111111111111111111"
		staleSHA   = "3333333333333333333333333333333333333333"
		actionsApp = int64(15368)
		otherApp   = int64(99999)
	)

	makeCheckRun := func(name, sha, status, conclusion string, appID int64) map[string]any {
		return map[string]any{
			"name":       name,
			"head_sha":   sha,
			"status":     status,
			"conclusion": conclusion,
			"app":        map[string]any{"id": appID},
		}
	}

	requiredRule := func(checks ...map[string]any) []map[string]any {
		return []map[string]any{
			{
				"type": "required_status_checks",
				"parameters": map[string]any{
					"required_status_checks": checks,
				},
			},
		}
	}

	tests := []struct {
		name        string
		mode        checkMode
		rules       []map[string]any
		checkRuns   []map[string]any
		wantMerge   bool
		wantErrPart string
		wantOutPart string
	}{
		{
			name: "all mode merges when all check runs pass including skipped and neutral",
			mode: checkModeAll,
			checkRuns: []map[string]any{
				makeCheckRun("test", headSHA, "completed", "success", actionsApp),
				makeCheckRun("lint-description", headSHA, "completed", "skipped", actionsApp),
				makeCheckRun("optional-info", headSHA, "completed", "neutral", otherApp),
			},
			wantMerge: true,
		},
		{
			name:        "all mode waits when no check runs exist",
			mode:        checkModeAll,
			checkRuns:   []map[string]any{},
			wantOutPart: "waiting for all checks to pass",
		},
		{
			name: "all mode waits when any check run fails",
			mode: checkModeAll,
			checkRuns: []map[string]any{
				makeCheckRun("test", headSHA, "completed", "success", actionsApp),
				makeCheckRun("lint", headSHA, "completed", "failure", actionsApp),
			},
			wantOutPart: "waiting for all checks to pass",
		},
		{
			name: "all mode waits when any check run is in progress",
			mode: checkModeAll,
			checkRuns: []map[string]any{
				makeCheckRun("test", headSHA, "in_progress", "", actionsApp),
			},
			wantOutPart: "waiting for all checks to pass",
		},
		{
			name: "all mode ignores check runs for stale head sha",
			mode: checkModeAll,
			checkRuns: []map[string]any{
				makeCheckRun("test", staleSHA, "completed", "success", actionsApp),
			},
			wantOutPart: "waiting for all checks to pass",
		},
		{
			name: "required mode merges when required checks pass even if non-required fails",
			mode: checkModeRequired,
			rules: requiredRule(
				map[string]any{"context": "test", "integration_id": actionsApp},
				map[string]any{"context": "lint"},
			),
			checkRuns: []map[string]any{
				makeCheckRun("test", headSHA, "completed", "success", actionsApp),
				makeCheckRun("lint", headSHA, "completed", "skipped", otherApp),
				makeCheckRun("optional-coverage", headSHA, "completed", "failure", otherApp),
			},
			wantMerge: true,
		},
		{
			name: "required mode rejects spoofed check run from wrong app id",
			mode: checkModeRequired,
			rules: requiredRule(
				map[string]any{"context": "test", "integration_id": actionsApp},
			),
			checkRuns: []map[string]any{
				makeCheckRun("test", headSHA, "completed", "success", otherApp),
			},
			wantOutPart: "waiting for required checks to pass",
		},
		{
			name: "required mode waits when a required check is missing",
			mode: checkModeRequired,
			rules: requiredRule(
				map[string]any{"context": "test", "integration_id": actionsApp},
				map[string]any{"context": "build", "integration_id": actionsApp},
			),
			checkRuns: []map[string]any{
				makeCheckRun("test", headSHA, "completed", "success", actionsApp),
			},
			wantOutPart: "waiting for required checks to pass",
		},
		{
			name:        "required mode fails closed when branch has no required status checks",
			mode:        checkModeRequired,
			rules:       []map[string]any{},
			wantErrPart: `no required status checks configured on branch "main"`,
		},
		{
			name:      "none mode merges without querying checks",
			mode:      checkModeNone,
			wantMerge: true,
		},
	}

	commitMessage := `build: bump example

---
updated-dependencies:
- dependency-name: github.com/example/pkg
  dependency-version: 1.0.1
  update-type: version-update:semver-patch
...
`

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				var mergeRequests atomic.Int32
				pr := map[string]any{
					"number": 7, "state": "open", "draft": false,
					"user": map[string]any{"id": dependabotID},
					"base": map[string]any{"ref": baseBranch},
					"head": map[string]any{
						"ref": "dependabot/gomod/test", "sha": headSHA,
						"repo": map[string]any{"full_name": repository},
					},
					"commits": 1,
				}

				server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					path := strings.TrimPrefix(r.URL.Path, "/repos/"+repository)
					switch {
					case path == "/rules/branches/"+baseBranch:
						_ = json.NewEncoder(w).Encode(tt.rules)
					case path == "/pulls":
						_ = json.NewEncoder(w).Encode([]any{pr})
					case path == "/pulls/7":
						_ = json.NewEncoder(w).Encode(pr)
					case path == "/commits/"+headSHA+"/check-runs":
						if tt.mode == checkModeNone {
							t.Error("check-runs should not be queried in none mode")
						}
						if got := r.URL.Query().Get("filter"); got != "latest" {
							t.Errorf("check-runs filter = %q, want latest", got)
						}
						_ = json.NewEncoder(w).Encode(map[string]any{"check_runs": tt.checkRuns})
					case path == "/pulls/7/commits":
						_ = json.NewEncoder(w).Encode([]any{map[string]any{
							"sha":       headSHA,
							"author":    map[string]any{"id": dependabotID},
							"committer": map[string]any{"id": webFlowID},
							"commit": map[string]any{
								"verification": map[string]any{"verified": true},
								"message":      commitMessage,
							},
						}})
					case path == "/pulls/7/merge-async" && r.Method == http.MethodPut:
						mergeRequests.Add(1)
						_ = json.NewEncoder(w).Encode(map[string]any{"status": "merged"})
					default:
						t.Errorf("unexpected request: %s %s", r.Method, r.URL)
						http.NotFound(w, r)
					}
				}))
				defer server.Close()

				var out bytes.Buffer
				merger := automerger{
					api: &githubAPI{
						baseURL:    server.URL,
						repository: repository,
						token:      "test-token",
						http:       server.Client(),
					},
					policy: mergePolicy{
						baseBranch:         baseBranch,
						checkMode:          tt.mode,
						mergeMethod:        "squash",
						allowedUpdateTypes: []string{"version-update:semver-patch"},
					},
					out: &out,
				}

				err := merger.run(t.Context())
				if tt.wantErrPart != "" {
					if err == nil {
						t.Fatalf("run() error = nil, want substring %q", tt.wantErrPart)
					}
					if !strings.Contains(err.Error(), tt.wantErrPart) {
						t.Errorf("run() error = %q, want substring %q", err.Error(), tt.wantErrPart)
					}
					return
				}
				if err != nil {
					t.Fatalf("run() unexpected error: %v", err)
				}

				var want int32
				if tt.wantMerge {
					want = 1
				}
				if got := mergeRequests.Load(); got != want {
					t.Errorf("merge requests = %d, want %d", got, want)
				}
				if tt.wantOutPart != "" && !strings.Contains(out.String(), tt.wantOutPart) {
					t.Errorf("stdout = %q, want substring %q", out.String(), tt.wantOutPart)
				}
			})
		})
	}
}

func TestAutomergerRunContinuesAfterFailure(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const (
			repository = "example-org/caller-repo"
			baseBranch = "main"
		)
		var processedSecond atomic.Bool

		server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path := strings.TrimPrefix(r.URL.Path, "/repos/"+repository)
			switch path {
			case "/pulls":
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{
						"number": 1, "state": "open", "draft": false,
						"user": map[string]any{"id": dependabotID},
						"base": map[string]any{"ref": baseBranch},
						"head": map[string]any{
							"ref":  "dependabot/gomod/one",
							"sha":  "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
							"repo": map[string]any{"full_name": repository},
						},
					},
					{
						"number": 2, "state": "open", "draft": false,
						"user": map[string]any{"id": dependabotID},
						"base": map[string]any{"ref": baseBranch},
						"head": map[string]any{
							"ref":  "dependabot/gomod/two",
							"sha":  "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
							"repo": map[string]any{"full_name": repository},
						},
					},
				})
			case "/pulls/1":
				http.Error(w, `{"message":"internal error"}`, http.StatusInternalServerError)
			case "/pulls/2":
				processedSecond.Store(true)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"number": 2, "state": "closed",
				})
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()

		var out bytes.Buffer
		merger := automerger{
			api: &githubAPI{
				baseURL:    server.URL,
				repository: repository,
				token:      "test-token",
				http:       server.Client(),
			},
			policy: mergePolicy{
				baseBranch:         baseBranch,
				checkMode:          checkModeWorkflows,
				workflows:          []string{"ci.yaml"},
				mergeMethod:        "squash",
				allowedUpdateTypes: []string{"version-update:semver-patch"},
			},
			out: &out,
		}

		err := merger.run(t.Context())
		if err == nil {
			t.Fatal("run() error = nil, want error from PR #1")
		}
		if !strings.Contains(err.Error(), "pull request #1") {
			t.Errorf("run() error = %q, want PR #1 context", err.Error())
		}
		if !processedSecond.Load() {
			t.Error("expected PR #2 to still be processed after PR #1 failed")
		}
	})
}

func TestRunRepositories(t *testing.T) {
	t.Parallel()

	const commitMessage = `build: bump example

---
updated-dependencies:
- dependency-name: github.com/example/pkg
  dependency-version: 1.0.1
  update-type: version-update:semver-patch
...
`

	type repoFixture struct {
		defaultBranch string
		requiredCheck string
		prNumber      int
		headSHA       string
		statusCode    int
	}

	makeServer := func(t *testing.T, fixtures map[string]repoFixture, merged *[]string) *httptest.Server {
		t.Helper()
		return httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			trimmed, ok := strings.CutPrefix(r.URL.Path, "/repos/")
			if !ok {
				http.NotFound(w, r)
				return
			}
			parts := strings.SplitN(trimmed, "/", 3)
			if len(parts) < 2 {
				http.NotFound(w, r)
				return
			}
			repo := parts[0] + "/" + parts[1]
			subpath := ""
			if len(parts) == 3 {
				subpath = "/" + parts[2]
			}
			fixture, exists := fixtures[repo]
			if !exists {
				http.NotFound(w, r)
				return
			}
			if fixture.statusCode != 0 {
				http.Error(w, `{"message":"not accessible"}`, fixture.statusCode)
				return
			}

			pr := map[string]any{
				"number": fixture.prNumber, "state": "open", "draft": false,
				"user": map[string]any{"id": dependabotID},
				"base": map[string]any{"ref": fixture.defaultBranch},
				"head": map[string]any{
					"ref": "dependabot/gomod/test", "sha": fixture.headSHA,
					"repo": map[string]any{"full_name": repo},
				},
				"commits": 1,
			}

			switch {
			case subpath == "":
				_ = json.NewEncoder(w).Encode(map[string]any{"default_branch": fixture.defaultBranch})
			case subpath == "/rules/branches/"+fixture.defaultBranch:
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{
						"type": "required_status_checks",
						"parameters": map[string]any{
							"required_status_checks": []map[string]any{
								{"context": fixture.requiredCheck},
							},
						},
					},
				})
			case subpath == "/pulls":
				if got := r.URL.Query().Get("base"); got != fixture.defaultBranch {
					t.Errorf("%s pulls base = %q, want %q", repo, got, fixture.defaultBranch)
				}
				_ = json.NewEncoder(w).Encode([]any{pr})
			case subpath == fmt.Sprintf("/pulls/%d", fixture.prNumber):
				_ = json.NewEncoder(w).Encode(pr)
			case subpath == "/commits/"+fixture.headSHA+"/check-runs":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"check_runs": []map[string]any{
						{
							"name":       fixture.requiredCheck,
							"head_sha":   fixture.headSHA,
							"status":     "completed",
							"conclusion": "success",
						},
					},
				})
			case subpath == fmt.Sprintf("/pulls/%d/commits", fixture.prNumber):
				_ = json.NewEncoder(w).Encode([]any{map[string]any{
					"sha":       fixture.headSHA,
					"author":    map[string]any{"id": dependabotID},
					"committer": map[string]any{"id": webFlowID},
					"commit": map[string]any{
						"verification": map[string]any{"verified": true},
						"message":      commitMessage,
					},
				}})
			case subpath == fmt.Sprintf("/pulls/%d/merge-async", fixture.prNumber) && r.Method == http.MethodPut:
				*merged = append(*merged, repo)
				_ = json.NewEncoder(w).Encode(map[string]any{"status": "merged"})
			default:
				t.Errorf("unexpected request: %s %s", r.Method, r.URL)
				http.NotFound(w, r)
			}
		}))
	}

	t.Run("multiple repositories resolve distinct default branches and isolate required checks", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			var merged []string
			server := makeServer(t, map[string]repoFixture{
				"example-org/repo-a": {
					defaultBranch: "main",
					requiredCheck: "build",
					prNumber:      10,
					headSHA:       "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				},
				"example-org/repo-b": {
					defaultBranch: "master",
					requiredCheck: "test",
					prNumber:      20,
					headSHA:       "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
				},
			}, &merged)
			defer server.Close()

			var out bytes.Buffer
			cfg := config{
				token:                "test-token",
				repositories:         []string{"example-org/repo-a", "example-org/repo-b"},
				resolveDefaultBranch: true,
				policy: mergePolicy{
					checkMode:          checkModeRequired,
					mergeMethod:        "squash",
					allowedUpdateTypes: []string{"version-update:semver-patch"},
				},
			}

			if err := runRepositories(t.Context(), server.URL, server.Client(), cfg, &out); err != nil {
				t.Fatalf("runRepositories() unexpected error: %v", err)
			}
			wantMerged := []string{"example-org/repo-a", "example-org/repo-b"}
			if !slices.Equal(merged, wantMerged) {
				t.Errorf("merged = %v, want %v", merged, wantMerged)
			}
			if !strings.Contains(out.String(), "example-org/repo-a PR #10: merged") {
				t.Errorf("stdout = %q, want repo-a prefixed line", out.String())
			}
			if !strings.Contains(out.String(), "example-org/repo-b PR #20: merged") {
				t.Errorf("stdout = %q, want repo-b prefixed line", out.String())
			}
		})
	})

	t.Run("single explicit repository resolves default branch without log prefix", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			var merged []string
			server := makeServer(t, map[string]repoFixture{
				"example-org/only-repo": {
					defaultBranch: "trunk",
					requiredCheck: "ci",
					prNumber:      5,
					headSHA:       "cccccccccccccccccccccccccccccccccccccccc",
				},
			}, &merged)
			defer server.Close()

			var out bytes.Buffer
			cfg := config{
				token:                "test-token",
				repositories:         []string{"example-org/only-repo"},
				resolveDefaultBranch: true,
				policy: mergePolicy{
					checkMode:          checkModeRequired,
					mergeMethod:        "squash",
					allowedUpdateTypes: []string{"version-update:semver-patch"},
				},
			}

			if err := runRepositories(t.Context(), server.URL, server.Client(), cfg, &out); err != nil {
				t.Fatalf("runRepositories() unexpected error: %v", err)
			}
			if !strings.HasPrefix(out.String(), "PR #5: merged ") {
				t.Errorf("stdout = %q, want unprefixed single-repo output", out.String())
			}
		})
	})

	t.Run("continues to remaining repositories after a failure", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			var merged []string
			server := makeServer(t, map[string]repoFixture{
				"example-org/repo-a": {statusCode: http.StatusNotFound},
				"example-org/repo-b": {
					defaultBranch: "main",
					requiredCheck: "test",
					prNumber:      2,
					headSHA:       "dddddddddddddddddddddddddddddddddddddddd",
				},
			}, &merged)
			defer server.Close()

			var out bytes.Buffer
			cfg := config{
				token:                "test-token",
				repositories:         []string{"example-org/repo-a", "example-org/repo-b"},
				resolveDefaultBranch: true,
				policy: mergePolicy{
					checkMode:          checkModeRequired,
					mergeMethod:        "squash",
					allowedUpdateTypes: []string{"version-update:semver-patch"},
				},
			}

			err := runRepositories(t.Context(), server.URL, server.Client(), cfg, &out)
			if err == nil {
				t.Fatal("runRepositories() error = nil, want error from repo-a")
			}
			if !strings.Contains(err.Error(), "repository example-org/repo-a") {
				t.Errorf("runRepositories() error = %q, want repo-a context", err.Error())
			}
			if !slices.Equal(merged, []string{"example-org/repo-b"}) {
				t.Errorf("merged = %v, want [example-org/repo-b]", merged)
			}
		})
	})

	t.Run("stops cleanly when context is already canceled", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		var out bytes.Buffer
		cfg := config{
			token:        "test-token",
			repositories: []string{"example-org/repo-a"},
		}
		err := runRepositories(ctx, "http://127.0.0.1:0", http.DefaultClient, cfg, &out)
		if !errors.Is(err, context.Canceled) {
			t.Errorf("runRepositories() error = %v, want context.Canceled", err)
		}
	})
}
