// Command dependabot-automerge merges Dependabot PRs after checks pass.
package main

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"
)

const (
	dependabotID = 49699333
	webFlowID    = 19864447

	exitSuccess    = 0
	exitError      = 1
	exitUsageError = 2

	defaultRunTimeout  = 4 * time.Minute
	defaultHTTPTimeout = 15 * time.Second
)

type checkMode int

const (
	checkModeUnknown checkMode = iota
	checkModeAll
	checkModeRequired
	checkModeNone
	checkModeWorkflows
)

var (
	repositoryName   = regexp.MustCompile(`^[A-Za-z0-9-]+/[A-Za-z0-9_.-]+$`)
	workflowFilename = regexp.MustCompile(`^[A-Za-z0-9_.-]+\.ya?ml$`)
)

type config struct {
	token      string
	repository string
	policy     mergePolicy
}

type mergePolicy struct {
	baseBranch         string
	checkMode          checkMode
	workflows          []string
	mergeMethod        string
	allowedGroups      []string
	allowedUpdateTypes []string
}

type pullRequest struct {
	Number int    `json:"number"`
	State  string `json:"state"`
	Draft  bool   `json:"draft"`
	User   struct {
		ID int64 `json:"id"`
	} `json:"user"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
	Head struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
	Commits int `json:"commits"`
}

type pullCommit struct {
	SHA    string `json:"sha"`
	Author struct {
		ID int64 `json:"id"`
	} `json:"author"`
	Committer struct {
		ID int64 `json:"id"`
	} `json:"committer"`
	Commit struct {
		Message      string `json:"message"`
		Verification struct {
			Verified bool `json:"verified"`
		} `json:"verification"`
	} `json:"commit"`
}

type mergeCandidate struct {
	number  int
	headSHA string
}

type automerger struct {
	api            *githubAPI
	policy         mergePolicy
	out            io.Writer
	requiredChecks []requiredStatusCheck
}

func main() {
	os.Exit(runCLI(os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

func runCLI(
	args []string,
	getenv func(string) string,
	stdout io.Writer,
	stderr io.Writer,
) int {
	if len(args) > 0 {
		_, _ = fmt.Fprintln(stderr, "usage: dependabot-automerge")
		return exitUsageError
	}

	cfg, err := parseConfig(getenv)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return exitError
	}

	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	ctx, cancel := context.WithTimeout(sigCtx, defaultRunTimeout)
	defer cancel()

	merger := automerger{
		api: &githubAPI{
			baseURL:    "https://api.github.com",
			repository: cfg.repository,
			token:      cfg.token,
			http:       newHTTPClient(),
		},
		policy: cfg.policy,
		out:    stdout,
	}
	if err := merger.run(ctx); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return exitError
	}
	return exitSuccess
}

func newHTTPClient() *http.Client {
	var transport *http.Transport
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		transport = base.Clone()
	} else {
		transport = &http.Transport{}
	}
	transport.TLSClientConfig = &tls.Config{
		MinVersion: tls.VersionTLS12,
	}
	return &http.Client{
		Timeout:   defaultHTTPTimeout,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func parseConfig(getenv func(string) string) (config, error) {
	token := getenv("GH_TOKEN")
	if token == "" {
		return config{}, errors.New("set GH_TOKEN to a github app installation token")
	}

	repository := getenv("GITHUB_REPOSITORY")
	if !repositoryName.MatchString(repository) {
		return config{}, fmt.Errorf("invalid GITHUB_REPOSITORY %q: expected owner/repository", repository)
	}

	baseBranch := getenv("GITHUB_REF_NAME")
	if baseBranch == "" {
		return config{}, errors.New("set GITHUB_REF_NAME to the target branch")
	}

	mode, workflows, err := parseChecks(getenv("DEPENDABOT_AUTOMERGE_CHECKS"))
	if err != nil {
		return config{}, err
	}

	mergeMethod := cmp.Or(getenv("DEPENDABOT_AUTOMERGE_MERGE_METHOD"), "squash")
	switch mergeMethod {
	case "merge", "squash", "rebase":
	default:
		return config{}, fmt.Errorf(
			"invalid DEPENDABOT_AUTOMERGE_MERGE_METHOD %q: expected merge, squash, or rebase",
			mergeMethod,
		)
	}

	rawTypes := strings.Fields(getenv("DEPENDABOT_AUTOMERGE_ALLOWED_UPDATE_TYPES"))
	if len(rawTypes) == 0 {
		return config{}, errors.New(
			"set DEPENDABOT_AUTOMERGE_ALLOWED_UPDATE_TYPES to at least one of major, minor, or patch",
		)
	}
	updateTypes := make([]string, len(rawTypes))
	for i, updateType := range rawTypes {
		switch updateType {
		case "major", "minor", "patch":
			updateTypes[i] = "version-update:semver-" + updateType
		default:
			return config{}, fmt.Errorf(
				"invalid update type %q in DEPENDABOT_AUTOMERGE_ALLOWED_UPDATE_TYPES: expected major, minor, or patch",
				updateType,
			)
		}
	}

	return config{
		token:      token,
		repository: repository,
		policy: mergePolicy{
			baseBranch:         baseBranch,
			checkMode:          mode,
			workflows:          workflows,
			mergeMethod:        mergeMethod,
			allowedGroups:      strings.Fields(getenv("DEPENDABOT_AUTOMERGE_ALLOWED_GROUPS")),
			allowedUpdateTypes: updateTypes,
		},
	}, nil
}

func parseChecks(raw string) (checkMode, []string, error) {
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return checkModeAll, nil, nil
	}
	if len(fields) == 1 {
		switch fields[0] {
		case "all":
			return checkModeAll, nil, nil
		case "required":
			return checkModeRequired, nil, nil
		case "none":
			return checkModeNone, nil, nil
		}
	}
	for _, workflow := range fields {
		if !workflowFilename.MatchString(workflow) {
			return checkModeUnknown, nil, fmt.Errorf(
				"invalid DEPENDABOT_AUTOMERGE_CHECKS value %q: expected all, required, none, or .yml/.yaml filenames",
				workflow,
			)
		}
	}
	return checkModeWorkflows, fields, nil
}

func (a *automerger) run(ctx context.Context) error {
	if a.policy.checkMode == checkModeRequired {
		required, err := a.api.requiredStatusChecks(ctx, a.policy.baseBranch)
		if err != nil {
			return err
		}
		if len(required) == 0 {
			return fmt.Errorf("no required status checks configured on branch %q", a.policy.baseBranch)
		}
		a.requiredChecks = required
	}

	prs, err := list[pullRequest](
		ctx,
		a.api,
		"/pulls",
		url.Values{
			"state": {"open"},
			"base":  {a.policy.baseBranch},
		},
	)
	if err != nil {
		return err
	}

	failures := []error{}
	for _, pr := range prs {
		if !pr.isDependabotUpdate(a.api.repository, a.policy.baseBranch) {
			continue
		}
		if err := a.process(ctx, pr.Number); err != nil {
			failures = append(failures, fmt.Errorf("pull request #%d: %w", pr.Number, err))
		}
	}
	return errors.Join(failures...)
}

func (a *automerger) process(ctx context.Context, number int) error {
	var pr pullRequest
	path := fmt.Sprintf("/pulls/%d", number)
	if err := a.api.get(ctx, path, nil, &pr); err != nil {
		return err
	}

	isMatchingPR := pr.Number == number && pr.State == "open"
	isTargetUpdate := pr.isDependabotUpdate(a.api.repository, a.policy.baseBranch)
	if !isMatchingPR || !isTargetUpdate {
		return nil
	}
	if pr.Head.SHA == "" {
		return errors.New("github response missing pull request head sha")
	}

	waitingReason, err := a.checksWaitingReason(ctx, pr)
	if err != nil {
		return err
	}
	if waitingReason != "" {
		_, err := fmt.Fprintf(a.out, "PR #%d: %s\n", number, waitingReason)
		return err
	}

	commits, err := list[pullCommit](ctx, a.api, path+"/commits", nil)
	if err != nil {
		return err
	}
	if !onlyDependabotCommits(pr, commits) {
		_, err := fmt.Fprintf(a.out, "PR #%d: the commits require manual review\n", number)
		return err
	}
	if !eligibleUpdates(commits, a.policy) {
		_, err := fmt.Fprintf(a.out, "PR #%d: dependency updates require manual review\n", number)
		return err
	}

	candidate := mergeCandidate{
		number:  number,
		headSHA: pr.Head.SHA,
	}
	if err := a.api.merge(ctx, candidate, a.policy.mergeMethod); err != nil {
		return err
	}
	_, err = fmt.Fprintf(a.out, "PR #%d: merged %s using %s\n", candidate.number, candidate.headSHA, a.policy.mergeMethod)
	return err
}

func (a *automerger) checksWaitingReason(ctx context.Context, pr pullRequest) (string, error) {
	switch a.policy.checkMode {
	case checkModeNone:
		return "", nil
	case checkModeAll:
		runs, err := a.api.checkRuns(ctx, pr.Head.SHA)
		if err != nil {
			return "", err
		}
		if !allCheckRunsPassed(pr.Head.SHA, runs) {
			return "waiting for all checks to pass on the current head", nil
		}
		return "", nil
	case checkModeRequired:
		runs, err := a.api.checkRuns(ctx, pr.Head.SHA)
		if err != nil {
			return "", err
		}
		if !requiredCheckRunsPassed(pr.Head.SHA, a.requiredChecks, runs) {
			return "waiting for required checks to pass on the current head", nil
		}
		return "", nil
	case checkModeWorkflows:
		// The workflow runs API associates pull_request runs with the PR head SHA.
		for _, workflow := range a.policy.workflows {
			passed, err := a.api.workflowPassed(ctx, workflow, pr.Head.Ref, pr.Head.SHA)
			if err != nil {
				return "", err
			}
			if !passed {
				return fmt.Sprintf("waiting for %s to pass on the current head", workflow), nil
			}
		}
		return "", nil
	default:
		return "", fmt.Errorf("unknown check mode: %d", a.policy.checkMode)
	}
}

func (pr pullRequest) isDependabotUpdate(repository, baseBranch string) bool {
	isDependabotAuthor := !pr.Draft && pr.User.ID == dependabotID
	isSameRepoBase := pr.Base.Ref == baseBranch && pr.Head.Repo.FullName == repository
	isDependabotBranch := strings.HasPrefix(pr.Head.Ref, "dependabot/")
	return isDependabotAuthor && isSameRepoBase && isDependabotBranch
}

func onlyDependabotCommits(pr pullRequest, commits []pullCommit) bool {
	hasCompleteHistory := len(commits) > 0 && len(commits) == pr.Commits
	if !hasCompleteHistory || commits[len(commits)-1].SHA != pr.Head.SHA {
		return false
	}
	for _, commit := range commits {
		isDependabotAuthor := commit.Author.ID == dependabotID
		isTrustedCommitter := commit.Committer.ID == webFlowID || commit.Committer.ID == dependabotID
		if !isDependabotAuthor || !commit.Commit.Verification.Verified || !isTrustedCommitter {
			return false
		}
	}
	return true
}

func isPassingCheckRun(headSHA string, run checkRun) bool {
	matchesHead := run.HeadSHA == headSHA
	isCompleted := run.Status == "completed"
	isPassingConclusion := run.Conclusion == "success" || run.Conclusion == "skipped" || run.Conclusion == "neutral"
	return matchesHead && isCompleted && isPassingConclusion
}

func allCheckRunsPassed(headSHA string, runs []checkRun) bool {
	if len(runs) == 0 {
		return false
	}
	for _, run := range runs {
		if !isPassingCheckRun(headSHA, run) {
			return false
		}
	}
	return true
}

func requiredCheckRunsPassed(headSHA string, required []requiredStatusCheck, runs []checkRun) bool {
	if len(required) == 0 {
		return false
	}
	for _, req := range required {
		matched := 0
		for _, run := range runs {
			if !matchesRequiredCheck(req, run) {
				continue
			}
			matched++
			if !isPassingCheckRun(headSHA, run) {
				return false
			}
		}
		if matched == 0 {
			return false
		}
	}
	return true
}

func matchesRequiredCheck(req requiredStatusCheck, run checkRun) bool {
	if run.Name != req.Context {
		return false
	}
	if req.IntegrationID != nil && *req.IntegrationID > 0 {
		return run.App.ID == *req.IntegrationID
	}
	return true
}
