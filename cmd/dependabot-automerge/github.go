package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	pageSize         = 100
	maxResponseBytes = 16 << 20
	maxDrainBytes    = 4096
	mergePollTimeout = 30 * time.Second
	mergePollStep    = time.Second
)

type githubAPI struct {
	baseURL    string
	repository string
	token      string
	http       *http.Client
}

type checkRun struct {
	Name       string `json:"name"`
	HeadSHA    string `json:"head_sha"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	App        struct {
		ID int64 `json:"id"`
	} `json:"app"`
}

type branchRule struct {
	Type       string          `json:"type"`
	Parameters json.RawMessage `json:"parameters"`
}

type requiredStatusCheck struct {
	Context       string `json:"context"`
	IntegrationID *int64 `json:"integration_id"`
}

func (api *githubAPI) get(ctx context.Context, path string, query url.Values, out any) error {
	if len(query) != 0 {
		path += "?" + query.Encode()
	}
	return api.request(ctx, http.MethodGet, path, http.NoBody, out)
}

func (api *githubAPI) put(ctx context.Context, path string, body io.Reader, out any) error {
	return api.request(ctx, http.MethodPut, path, body, out)
}

func (api *githubAPI) request(
	ctx context.Context,
	method string,
	path string,
	body io.Reader,
	out any,
) error {
	req, err := http.NewRequestWithContext(ctx, method, api.baseURL+"/repos/"+api.repository+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+api.token)
	req.Header.Set("X-GitHub-Api-Version", "2026-03-10")
	if method == http.MethodPut {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := api.http.Do(req)
	if err != nil {
		return err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDrainBytes))
		_ = resp.Body.Close()
	}()

	response := io.LimitReader(resp.Body, maxResponseBytes)
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		var failure struct {
			Message string `json:"message"`
		}
		_ = json.NewDecoder(response).Decode(&failure)
		msg := cmp.Or(failure.Message, http.StatusText(resp.StatusCode))
		return fmt.Errorf("github %s %s: http %d: %s", method, req.URL.Path, resp.StatusCode, msg)
	}
	if err := json.NewDecoder(response).Decode(out); err != nil {
		return fmt.Errorf("decode github response for %s %s: %w", method, req.URL.Path, err)
	}
	return nil
}

func list[T any](ctx context.Context, api *githubAPI, path string, query url.Values) ([]T, error) {
	params := maps.Clone(query)
	if params == nil {
		params = url.Values{}
	}
	params.Set("per_page", strconv.Itoa(pageSize))

	items := []T{}
	for page := 1; ; page++ {
		var batch []T
		params.Set("page", strconv.Itoa(page))
		if err := api.get(ctx, path, params, &batch); err != nil {
			return nil, err
		}
		items = append(items, batch...)
		if len(batch) < pageSize {
			return items, nil
		}
	}
}

func (api *githubAPI) defaultBranch(ctx context.Context) (string, error) {
	var repo struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := api.get(ctx, "", nil, &repo); err != nil {
		return "", err
	}
	if repo.DefaultBranch == "" {
		return "", errors.New("github response missing repository default branch")
	}
	return repo.DefaultBranch, nil
}

func (api *githubAPI) checkRuns(ctx context.Context, headSHA string) ([]checkRun, error) {
	path := "/commits/" + url.PathEscape(headSHA) + "/check-runs"
	params := url.Values{
		"filter":   {"latest"},
		"per_page": {strconv.Itoa(pageSize)},
	}

	runs := []checkRun{}
	for page := 1; ; page++ {
		var result struct {
			CheckRuns []checkRun `json:"check_runs"`
		}
		params.Set("page", strconv.Itoa(page))
		if err := api.get(ctx, path, params, &result); err != nil {
			return nil, err
		}
		runs = append(runs, result.CheckRuns...)
		if len(result.CheckRuns) < pageSize {
			return runs, nil
		}
	}
}

func (api *githubAPI) requiredStatusChecks(ctx context.Context, branch string) ([]requiredStatusCheck, error) {
	rules, err := list[branchRule](ctx, api, "/rules/branches/"+escapeBranchPath(branch), nil)
	if err != nil {
		return nil, err
	}

	checks := []requiredStatusCheck{}
	for _, rule := range rules {
		if rule.Type != "required_status_checks" {
			continue
		}
		var params struct {
			RequiredStatusChecks []requiredStatusCheck `json:"required_status_checks"`
		}
		if err := json.Unmarshal(rule.Parameters, &params); err != nil {
			return nil, fmt.Errorf("decode required_status_checks rule: %w", err)
		}
		for _, check := range params.RequiredStatusChecks {
			if check.Context != "" {
				checks = append(checks, check)
			}
		}
	}
	return checks, nil
}

func escapeBranchPath(branch string) string {
	parts := strings.Split(branch, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}

func (api *githubAPI) workflowPassed(ctx context.Context, workflow, branch, headSHA string) (bool, error) {
	query := url.Values{
		"event":    {"pull_request"},
		"branch":   {branch},
		"head_sha": {headSHA},
		"per_page": {"1"},
	}
	var result struct {
		Runs []struct {
			HeadSHA    string `json:"head_sha"`
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
		} `json:"workflow_runs"`
	}
	path := "/actions/workflows/" + url.PathEscape(workflow) + "/runs"
	if err := api.get(ctx, path, query, &result); err != nil {
		return false, err
	}
	if len(result.Runs) != 1 {
		return false, nil
	}

	latest := result.Runs[0]
	matchesHead := latest.HeadSHA == headSHA
	isCompleted := latest.Status == "completed"
	isSuccess := latest.Conclusion == "success"
	return matchesHead && isCompleted && isSuccess, nil
}

type mergeResult struct {
	Status  string `json:"status"`
	Details struct {
		UUID    string `json:"uuid"`
		Message string `json:"message"`
	} `json:"details"`
}

func (api *githubAPI) merge(ctx context.Context, candidate mergeCandidate, method string) error {
	path := fmt.Sprintf("/pulls/%d/merge-async", candidate.number)

	var body bytes.Buffer
	if err := json.NewEncoder(&body).Encode(struct {
		SHA         string `json:"sha"`
		MergeMethod string `json:"merge_method"`
		MergeAction string `json:"merge_action"`
		BypassRules bool   `json:"bypass_rules"`
	}{
		SHA:         candidate.headSHA,
		MergeMethod: method,
		MergeAction: "direct_merge",
		BypassRules: true,
	}); err != nil {
		return err
	}

	var result mergeResult
	if err := api.put(ctx, path, &body, &result); err != nil {
		return err
	}
	if result.Status == "pending" {
		if result.Details.UUID == "" {
			return errors.New("github accepted merge without request id")
		}
		pollPath := path + "/" + url.PathEscape(result.Details.UUID)
		pollCtx, cancel := context.WithTimeout(ctx, mergePollTimeout)
		defer cancel()

		ticker := time.NewTicker(mergePollStep)
		defer ticker.Stop()
		for result.Status == "pending" {
			select {
			case <-pollCtx.Done():
				return fmt.Errorf("wait for merge result: %w", pollCtx.Err())
			case <-ticker.C:
				if err := api.get(pollCtx, pollPath, nil, &result); err != nil {
					return fmt.Errorf("wait for merge result: %w", err)
				}
			}
		}
	}
	if result.Status != "merged" {
		if result.Details.Message == "" {
			return fmt.Errorf("github merge returned %q", result.Status)
		}
		return fmt.Errorf("github merge returned %q: %s", result.Status, result.Details.Message)
	}
	return nil
}
