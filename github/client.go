// Package github talks to the GitHub REST API.
package github

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

const defaultBaseURL = "https://api.github.com"

// Client calls the GitHub API with a token.
type Client struct {
	httpClient *http.Client
	baseURL    string
	token      string
}

// NewClient returns a Client that authenticates with token.
func NewClient(token string) *Client {
	return &Client{
		httpClient: &http.Client{Timeout: 30 * time.Second},
		baseURL:    defaultBaseURL,
		token:      token,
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
	CreatedAt    time.Time `json:"created_at"`
	RunStartedAt time.Time `json:"run_started_at"`
	UpdatedAt    time.Time `json:"updated_at"`
	HTMLURL      string    `json:"html_url"`
}

// Duration approximates how long the run took.
// For a completed run, updated_at is when it last changed, which is when it finished.
func (r WorkflowRun) Duration() time.Duration {
	return r.UpdatedAt.Sub(r.RunStartedAt)
}

// listRunsResponse matches the top level of the API response.
type listRunsResponse struct {
	TotalCount   int           `json:"total_count"`
	WorkflowRuns []WorkflowRun `json:"workflow_runs"`
}

// ListRuns returns the most recent runs of a workflow, newest first.
// repo is "owner/name"; workflow is the file name, e.g. "ci.yml".
func (c *Client) ListRuns(ctx context.Context, repo, workflow string, limit int) ([]WorkflowRun, error) {
	path := fmt.Sprintf("/repos/%s/actions/workflows/%s/runs?per_page=%d",
		repo, url.PathEscape(workflow), limit)

	var body listRunsResponse
	if err := c.get(ctx, path, &body); err != nil {
		return nil, fmt.Errorf("list runs of %s in %s: %w", workflow, repo, err)
	}
	return body.WorkflowRuns, nil
}

// get sends a GET request to path and decodes the JSON response into out.
func (c *Client) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "ci-doctor")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		// Read a little of the body for the error message; never the whole thing.
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("GitHub returned %s: %s", resp.Status, snippet)
	}

	return json.NewDecoder(resp.Body).Decode(out)
}
