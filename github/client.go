// Package github talks to the GitHub REST API.
package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const (
	defaultBaseURL = "https://api.github.com"
	maxPerPage     = 100 // GitHub's limit for one page

)

// jobPageSizes are tried in order when listing jobs. Job responses include every
// step, so pages are big: runs with over a hundred jobs made GitHub fail with
// 502 Bad Gateway even at 50 per page. Smaller pages mean more requests, so
// they are only used after a server error.
var jobPageSizes = []int{50, 20}

// errServer marks a 5xx response: GitHub failed, not the request. Unexported:
// callers only see it as a generic error.
var errServer = errors.New("GitHub server error")

// Errors callers can check with errors.Is.
var (
	ErrNotFound     = errors.New("not found")
	ErrUnauthorized = errors.New("unauthorized")
	ErrRateLimited  = errors.New("rate limit exceeded")
)

// Client calls the GitHub API with a token.
type Client struct {
	httpClient *http.Client // API calls (JSON)
	logClient  *http.Client // log downloads: longer timeout, never follows redirects
	baseURL    string
	token      string
}

// NewClient returns a Client that authenticates with token.
func NewClient(token string) *Client {
	return &Client{
		httpClient: &http.Client{Timeout: 30 * time.Second},
		logClient: &http.Client{
			Timeout: 2 * time.Minute,
			// Return redirects to us instead of following them, so we decide
			// where requests go and what they carry. See JobLog.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		baseURL: defaultBaseURL,
		token:   token,
	}
}

// WorkflowRun is one execution of a workflow.
// Only the fields ci-doctor needs are declared; the rest of the JSON is ignored.
type WorkflowRun struct {
	ID           int64     `json:"id"`
	RunNumber    int       `json:"run_number"`
	RunAttempt   int       `json:"run_attempt"`
	Event        string    `json:"event"`
	Status       string    `json:"status"`
	Conclusion   string    `json:"conclusion"`
	HeadBranch   string    `json:"head_branch"`
	HeadSHA      string    `json:"head_sha"` // the commit the run built
	Path         string    `json:"path"`     // workflow file, e.g. ".github/workflows/ci.yml"
	CreatedAt    time.Time `json:"created_at"`
	RunStartedAt time.Time `json:"run_started_at"`
	UpdatedAt    time.Time `json:"updated_at"`
	HTMLURL      string    `json:"html_url"`

	// Jobs is filled in by ListJobs; the runs API does not include it.
	Jobs []Job `json:"-"`
}

// Duration is the wall-clock time from the first job starting to the last job
// finishing, ignoring skipped jobs. It needs Jobs; without them it returns 0.
//
// The run's own updated_at is NOT a finish time: GitHub can touch old runs months
// later, which made durations like "5963h" appear on real repositories.
func (r WorkflowRun) Duration() time.Duration {
	var first, last time.Time
	for _, j := range r.Jobs {
		if !j.Ran() {
			continue
		}
		if first.IsZero() || j.StartedAt.Before(first) {
			first = j.StartedAt
		}
		if j.CompletedAt.After(last) {
			last = j.CompletedAt
		}
	}
	if first.IsZero() {
		return 0
	}
	return last.Sub(first)
}

// Job is one job of a workflow run, e.g. "build" or "test".
type Job struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	Status      string    `json:"status"`
	Conclusion  string    `json:"conclusion"`
	CreatedAt   time.Time `json:"created_at"` // queued
	StartedAt   time.Time `json:"started_at"` // picked up by a runner
	CompletedAt time.Time `json:"completed_at"`
	Steps       []Step    `json:"steps"`
}

// Duration is how long the job ran, excluding time waiting for a runner.
func (j Job) Duration() time.Duration {
	return j.CompletedAt.Sub(j.StartedAt)
}

// Ran reports whether the job actually executed (not skipped, has timestamps).
func (j Job) Ran() bool {
	return j.Conclusion != "skipped" && !j.StartedAt.IsZero() && !j.CompletedAt.IsZero()
}

// Step is one step of a job, e.g. "Build image".
type Step struct {
	Number      int       `json:"number"`
	Name        string    `json:"name"`
	Status      string    `json:"status"`
	Conclusion  string    `json:"conclusion"`
	StartedAt   time.Time `json:"started_at"`
	CompletedAt time.Time `json:"completed_at"`
}

// Duration is how long the step ran.
func (s Step) Duration() time.Duration {
	return s.CompletedAt.Sub(s.StartedAt)
}

// Ran reports whether the step actually executed (not skipped, has timestamps).
func (s Step) Ran() bool {
	return s.Conclusion != "skipped" && !s.StartedAt.IsZero() && !s.CompletedAt.IsZero()
}

// listJobsResponse matches the top level of the jobs API response.
type listJobsResponse struct {
	TotalCount int   `json:"total_count"`
	Jobs       []Job `json:"jobs"`
}

// ListJobs returns all jobs (with their steps) of the latest attempt of a run.
func (c *Client) ListJobs(ctx context.Context, repo string, runID int64) ([]Job, error) {
	var err error
	for _, size := range jobPageSizes {
		var jobs []Job
		jobs, err = c.listJobs(ctx, repo, runID, size)
		if !errors.Is(err, errServer) {
			return jobs, err // success, or an error a smaller page will not fix
		}
	}
	return nil, err
}

// listJobs fetches every page of a run's jobs at the given page size.
func (c *Client) listJobs(ctx context.Context, repo string, runID int64, perPage int) ([]Job, error) {
	var all []Job
	for page := 1; ; page++ {
		path := fmt.Sprintf("/repos/%s/actions/runs/%d/jobs?per_page=%d&page=%d", repo, runID, perPage, page)

		var body listJobsResponse
		if err := c.get(ctx, path, &body); err != nil {
			return nil, fmt.Errorf("list jobs of run %d in %s: %w", runID, repo, err)
		}
		all = append(all, body.Jobs...)

		if len(body.Jobs) < perPage || len(all) >= body.TotalCount {
			return all, nil
		}
	}
}

// DefaultBranch returns the repository's default branch (e.g. "main" or "trunk").
func (c *Client) DefaultBranch(ctx context.Context, repo string) (string, error) {
	var body struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := c.get(ctx, "/repos/"+repo, &body); err != nil {
		if errors.Is(err, ErrNotFound) {
			return "", fmt.Errorf("repository %s not found, or your token cannot see it: %w", repo, err)
		}
		return "", fmt.Errorf("get repository %s: %w", repo, err)
	}
	return body.DefaultBranch, nil
}

// ListRunsOptions filters which runs ListRuns returns.
type ListRunsOptions struct {
	Branch string // only runs on this branch; empty means all branches
	Status string // e.g. "success"; empty means any
	Limit  int    // maximum number of runs to return
}

// listRunsResponse matches the top level of the API response.
type listRunsResponse struct {
	TotalCount   int           `json:"total_count"`
	WorkflowRuns []WorkflowRun `json:"workflow_runs"`
}

// ListRuns returns the most recent runs of a workflow, newest first,
// fetching as many pages as needed to reach opts.Limit.
// repo is "owner/name"; workflow is the file name, e.g. "ci.yml".
func (c *Client) ListRuns(ctx context.Context, repo, workflow string, opts ListRunsOptions) ([]WorkflowRun, error) {
	// per_page must stay the same on every page, or page offsets shift.
	perPage := min(opts.Limit, maxPerPage)

	var all []WorkflowRun
	for page := 1; len(all) < opts.Limit; page++ {
		q := url.Values{}
		q.Set("per_page", strconv.Itoa(perPage))
		q.Set("page", strconv.Itoa(page))
		if opts.Branch != "" {
			q.Set("branch", opts.Branch)
		}
		if opts.Status != "" {
			q.Set("status", opts.Status)
		}
		path := fmt.Sprintf("/repos/%s/actions/workflows/%s/runs?%s",
			repo, url.PathEscape(workflow), q.Encode())

		var body listRunsResponse
		if err := c.get(ctx, path, &body); err != nil {
			if errors.Is(err, ErrNotFound) {
				return nil, fmt.Errorf("workflow %q not found in %s (check the file name): %w", workflow, repo, err)
			}
			return nil, fmt.Errorf("list runs of %s in %s: %w", workflow, repo, err)
		}

		all = append(all, body.WorkflowRuns...)

		// A short page means there is nothing more to fetch.
		if len(body.WorkflowRuns) < perPage {
			break
		}
	}

	if len(all) > opts.Limit {
		all = all[:opts.Limit]
	}
	return all, nil
}

// RecentPushRuns returns the latest successful runs (up to 100) of every
// workflow on branch that were started by a push. ci-doctor uses them to guess
// which workflow is the project's main CI when --workflow is not given.
func (c *Client) RecentPushRuns(ctx context.Context, repo, branch string) ([]WorkflowRun, error) {
	q := url.Values{}
	q.Set("branch", branch)
	q.Set("event", "push")
	q.Set("status", "success")
	q.Set("per_page", strconv.Itoa(maxPerPage))

	var body listRunsResponse
	if err := c.get(ctx, fmt.Sprintf("/repos/%s/actions/runs?%s", repo, q.Encode()), &body); err != nil {
		return nil, fmt.Errorf("list recent runs in %s: %w", repo, err)
	}
	return body.WorkflowRuns, nil
}

// get sends a GET request to path and decodes the JSON response into out.
func (c *Client) get(ctx context.Context, path string, out any) error {
	req, err := c.newRequest(ctx, path)
	if err != nil {
		return err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return statusError(resp)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// newRequest builds an authenticated GET request to the GitHub API.
// This is the only place the token is attached to a request.
func (c *Client) newRequest(ctx context.Context, path string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "ci-doctor")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	return req, nil
}

// statusError turns an unsuccessful API response into an error.
func statusError(resp *http.Response) error {
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return fmt.Errorf("%w: the GitHub token is invalid or expired", ErrUnauthorized)

	case isRateLimited(resp):
		return fmt.Errorf("%w: try again after %s", ErrRateLimited, rateLimitReset(resp))

	case resp.StatusCode == http.StatusNotFound:
		return ErrNotFound

	default:
		// Read a little of the body for the error message; never the whole thing.
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		if resp.StatusCode >= 500 {
			return fmt.Errorf("%w: %s: %s", errServer, resp.Status, snippet)
		}
		return fmt.Errorf("GitHub returned %s: %s", resp.Status, snippet)
	}
}

// isRateLimited reports whether GitHub refused the request because the hourly quota is used up.
func isRateLimited(resp *http.Response) bool {
	limited := resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests
	return limited && resp.Header.Get("X-RateLimit-Remaining") == "0"
}

// rateLimitReset returns when the quota refills, as local clock time.
func rateLimitReset(resp *http.Response) string {
	secs, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64)
	if err != nil {
		return "a while"
	}
	return time.Unix(secs, 0).Local().Format("15:04")
}
