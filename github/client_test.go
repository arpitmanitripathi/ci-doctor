package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

const testToken = "test-token-do-not-leak"

// newTestClient starts a fake GitHub API that answers with handler,
// and returns a Client pointed at it. The server stops when the test ends.
func newTestClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	c := NewClient(testToken)
	c.baseURL = srv.URL
	return c
}

func TestListRunsSendsCorrectRequestAndDecodesResponse(t *testing.T) {
	fixture, err := os.ReadFile("testdata/runs_page.json")
	if err != nil {
		t.Fatal(err)
	}

	// The handler runs on the server's goroutine; a channel hands the request
	// back to the test safely.
	requests := make(chan *http.Request, 1)
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		requests <- r
		w.Write(fixture)
	})

	runs, err := c.ListRuns(context.Background(), "acme/app", "ci.yml", ListRunsOptions{
		Branch: "main", Status: "success", Limit: 30,
	})
	if err != nil {
		t.Fatalf("ListRuns returned error: %v", err)
	}
	req := <-requests

	// --- What we sent ---
	if want := "/repos/acme/app/actions/workflows/ci.yml/runs"; req.URL.Path != want {
		t.Errorf("path = %q, want %q", req.URL.Path, want)
	}
	wantQuery := map[string]string{"branch": "main", "status": "success", "per_page": "30", "page": "1"}
	for key, want := range wantQuery {
		if got := req.URL.Query().Get(key); got != want {
			t.Errorf("query %s = %q, want %q", key, got, want)
		}
	}
	wantHeaders := map[string]string{
		"Authorization":        "Bearer " + testToken,
		"Accept":               "application/vnd.github+json",
		"X-GitHub-Api-Version": "2022-11-28",
		"User-Agent":           "ci-doctor",
	}
	for key, want := range wantHeaders {
		if got := req.Header.Get(key); got != want {
			t.Errorf("header %s = %q, want %q", key, got, want)
		}
	}

	// --- What we decoded ---
	if len(runs) != 2 {
		t.Fatalf("got %d runs, want 2", len(runs))
	}
	first := runs[0]
	if first.ID != 9000000042 || first.RunNumber != 42 || first.Conclusion != "success" || first.Event != "push" {
		t.Errorf("first run decoded wrong: %+v", first)
	}
	if want := time.Date(2026, 11, 20, 10, 0, 5, 0, time.UTC); !first.RunStartedAt.Equal(want) {
		t.Errorf("run_started_at = %v, want %v", first.RunStartedAt, want)
	}
	if runs[1].RunAttempt != 2 {
		t.Errorf("second run attempt = %d, want 2", runs[1].RunAttempt)
	}
	if first.HeadSHA != "4242424242424242424242424242424242424242" {
		t.Errorf("head_sha = %q", first.HeadSHA)
	}
}

func TestListJobsDecodesJobsAndSteps(t *testing.T) {
	fixture, err := os.ReadFile("testdata/jobs_page.json")
	if err != nil {
		t.Fatal(err)
	}
	paths := make(chan string, 1)
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		paths <- r.URL.Path
		w.Write(fixture)
	})

	jobs, err := c.ListJobs(context.Background(), "acme/app", 9000000042)
	if err != nil {
		t.Fatalf("ListJobs returned error: %v", err)
	}
	if got, want := <-paths, "/repos/acme/app/actions/runs/9000000042/jobs"; got != want {
		t.Errorf("path = %q, want %q", got, want)
	}
	if len(jobs) != 3 {
		t.Fatalf("got %d jobs, want 3", len(jobs))
	}

	build := jobs[0]
	if build.Name != "build" || len(build.Steps) != 3 {
		t.Fatalf("build job decoded wrong: %+v", build)
	}
	if got, want := build.Duration(), 18*time.Minute; got != want {
		t.Errorf("build job duration = %v, want %v", got, want)
	}
	if got, want := build.Steps[1].Name, "Build image"; got != want {
		t.Errorf("step 2 name = %q, want %q", got, want)
	}
	if got, want := build.Steps[1].Duration(), 16*time.Minute; got != want {
		t.Errorf("Build image step duration = %v, want %v", got, want)
	}

	// The run lasts from the first job start (10:00) to the last job end (10:20).
	// The skipped job must not count.
	run := WorkflowRun{Jobs: jobs}
	if got, want := run.Duration(), 20*time.Minute; got != want {
		t.Errorf("run duration = %v, want %v", got, want)
	}
}

// Real bug found on a public repository: GitHub updated old runs months later,
// so updated_at - run_started_at produced durations like "5963h".
func TestRunDurationIgnoresUpdatedAt(t *testing.T) {
	start := time.Date(2026, 5, 23, 15, 42, 0, 0, time.UTC)
	run := WorkflowRun{
		RunStartedAt: start,
		UpdatedAt:    start.Add(6 * 30 * 24 * time.Hour), // touched six months later
		Jobs: []Job{
			{Conclusion: "success", StartedAt: start, CompletedAt: start.Add(8 * time.Minute)},
		},
	}
	if got, want := run.Duration(), 8*time.Minute; got != want {
		t.Errorf("duration = %v, want %v", got, want)
	}
}

func TestRunDurationWithoutJobsIsZero(t *testing.T) {
	if d := (WorkflowRun{}).Duration(); d != 0 {
		t.Errorf("duration = %v, want 0", d)
	}
	allSkipped := WorkflowRun{Jobs: []Job{{Conclusion: "skipped"}}}
	if d := allSkipped.Duration(); d != 0 {
		t.Errorf("duration with only skipped jobs = %v, want 0", d)
	}
}

func TestListRunsPaginates(t *testing.T) {
	const available = 250 // runs the fake server has in total

	tests := []struct {
		name         string
		limit        int
		wantRuns     int
		wantRequests int
	}{
		{name: "fits in one small page", limit: 5, wantRuns: 5, wantRequests: 1},
		{name: "exactly one full page", limit: 100, wantRuns: 100, wantRequests: 1},
		{name: "needs two pages, trims the second", limit: 150, wantRuns: 150, wantRequests: 2},
		{name: "asks for more than exist, stops on short page", limit: 300, wantRuns: 250, wantRequests: 3},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			seen := make(chan url.Values, 10)
			c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				seen <- q
				page, _ := strconv.Atoi(q.Get("page"))
				perPage, _ := strconv.Atoi(q.Get("per_page"))

				// Serve runs numbered available, available-1, ... like GitHub (newest first).
				var body listRunsResponse
				body.TotalCount = available
				for i := (page - 1) * perPage; i < min(page*perPage, available); i++ {
					body.WorkflowRuns = append(body.WorkflowRuns, WorkflowRun{ID: int64(i + 1), RunNumber: available - i})
				}
				json.NewEncoder(w).Encode(body)
			})

			runs, err := c.ListRuns(context.Background(), "acme/app", "ci.yml", ListRunsOptions{Limit: tt.limit})
			if err != nil {
				t.Fatalf("ListRuns returned error: %v", err)
			}

			if len(runs) != tt.wantRuns {
				t.Errorf("got %d runs, want %d", len(runs), tt.wantRuns)
			}
			if len(seen) != tt.wantRequests {
				t.Errorf("made %d requests, want %d", len(seen), tt.wantRequests)
			}

			// per_page must be identical on every page, or pages overlap or skip runs.
			close(seen)
			perPages := map[string]bool{}
			for q := range seen {
				perPages[q.Get("per_page")] = true
			}
			if len(perPages) != 1 {
				t.Errorf("per_page changed between pages: %v", perPages)
			}

			// No duplicates.
			unique := map[int]bool{}
			for _, r := range runs {
				unique[r.RunNumber] = true
			}
			if len(unique) != len(runs) {
				t.Errorf("got %d duplicate runs", len(runs)-len(unique))
			}
		})
	}
}

func TestGetMapsHTTPErrors(t *testing.T) {
	resetAt := time.Date(2026, 12, 6, 14, 30, 0, 0, time.UTC)

	tests := []struct {
		name     string
		status   int
		headers  map[string]string
		body     string
		wantErr  error  // sentinel error expected, or nil for a generic error
		wantText string // must appear in the error message
	}{
		{
			name:    "not found",
			status:  http.StatusNotFound,
			body:    `{"message":"Not Found"}`,
			wantErr: ErrNotFound,
		},
		{
			name:     "bad token",
			status:   http.StatusUnauthorized,
			wantErr:  ErrUnauthorized,
			wantText: "invalid or expired",
		},
		{
			name:     "rate limited (403)",
			status:   http.StatusForbidden,
			headers:  map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": strconv.FormatInt(resetAt.Unix(), 10)},
			wantErr:  ErrRateLimited,
			wantText: resetAt.Local().Format("15:04"),
		},
		{
			name:     "rate limited (429) without reset header",
			status:   http.StatusTooManyRequests,
			headers:  map[string]string{"X-RateLimit-Remaining": "0"},
			wantErr:  ErrRateLimited,
			wantText: "a while",
		},
		{
			name:     "forbidden but NOT rate limited",
			status:   http.StatusForbidden,
			headers:  map[string]string{"X-RateLimit-Remaining": "4000"},
			body:     "Resource not accessible by integration",
			wantText: "403 Forbidden",
		},
		{
			name:     "server error",
			status:   http.StatusInternalServerError,
			body:     "boom",
			wantText: "500 Internal Server Error: boom",
		},
	}

	sentinels := []error{ErrNotFound, ErrUnauthorized, ErrRateLimited}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				for k, v := range tt.headers {
					w.Header().Set(k, v)
				}
				w.WriteHeader(tt.status)
				w.Write([]byte(tt.body))
			})

			err := c.get(context.Background(), "/anything", &struct{}{})
			if err == nil {
				t.Fatal("expected an error, got nil")
			}

			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Errorf("error = %v, want it to wrap %v", err, tt.wantErr)
			}
			if tt.wantErr == nil {
				for _, s := range sentinels {
					if errors.Is(err, s) {
						t.Errorf("generic error must not be classified as %v", s)
					}
				}
			}
			if !strings.Contains(err.Error(), tt.wantText) {
				t.Errorf("error = %q, want it to contain %q", err, tt.wantText)
			}
			if strings.Contains(err.Error(), testToken) {
				t.Errorf("error message leaks the token: %q", err)
			}
		})
	}
}

func TestGetLimitsErrorBodySize(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(strings.Repeat("x", 100_000)))
	})

	err := c.get(context.Background(), "/anything", &struct{}{})
	if err == nil {
		t.Fatal("expected an error, got nil")
	}
	if len(err.Error()) > 1000 {
		t.Errorf("error message is %d bytes; huge bodies must be cut off", len(err.Error()))
	}
}

func TestGetStopsWhenContextIsCancelled(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done() // simulate a server that never answers
	})

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel() // what Ctrl+C does
	}()

	start := time.Now()
	err := c.get(ctx, "/anything", &struct{}{})

	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("took %v to stop; cancellation must be immediate", elapsed)
	}
}

func TestDefaultBranch(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/app" {
			t.Errorf("path = %q, want /repos/acme/app", r.URL.Path)
		}
		w.Write([]byte(`{"default_branch":"trunk","name":"app"}`))
	})

	got, err := c.DefaultBranch(context.Background(), "acme/app")
	if err != nil {
		t.Fatalf("DefaultBranch returned error: %v", err)
	}
	if got != "trunk" {
		t.Errorf("default branch = %q, want trunk", got)
	}
}

func TestNotFoundMessagesNameWhatWasMissing(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	ctx := context.Background()

	_, err := c.ListRuns(ctx, "acme/app", "nope.yml", ListRunsOptions{Limit: 1})
	if !errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), `workflow "nope.yml" not found in acme/app`) {
		t.Errorf("ListRuns 404 error = %v", err)
	}

	_, err = c.DefaultBranch(ctx, "acme/ghost")
	if !errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "repository acme/ghost not found") {
		t.Errorf("DefaultBranch 404 error = %v", err)
	}
}

// Like a real repository with 133 jobs per run: GitHub answered 502 Bad Gateway
// for big pages. ListJobs must retry with smaller pages.
func TestListJobsRetriesWithSmallerPagesOnServerError(t *testing.T) {
	const total = 45
	var sizes []string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		perPage, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		sizes = append(sizes, r.URL.Query().Get("per_page"))
		if perPage > 20 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		var jobs []string
		for id := (page-1)*perPage + 1; id <= min(page*perPage, total); id++ {
			jobs = append(jobs, fmt.Sprintf(`{"id": %d}`, id))
		}
		fmt.Fprintf(w, `{"total_count": %d, "jobs": [%s]}`, total, strings.Join(jobs, ","))
	})

	jobs, err := c.ListJobs(context.Background(), "acme/app", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != total || jobs[0].ID != 1 || jobs[total-1].ID != total {
		t.Errorf("got %d jobs, want %d in order", len(jobs), total)
	}
	if want := "50 20 20 20"; strings.Join(sizes, " ") != want {
		t.Errorf("per_page sequence = %q, want %q (one failed big page, then 3 small pages)", strings.Join(sizes, " "), want)
	}
}

func TestListJobsDoesNotRetryClientErrors(t *testing.T) {
	requests := 0
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(http.StatusUnauthorized)
	})
	_, err := c.ListJobs(context.Background(), "acme/app", 1)
	if !errors.Is(err, ErrUnauthorized) {
		t.Errorf("err = %v, want ErrUnauthorized", err)
	}
	if requests != 1 {
		t.Errorf("made %d requests, want 1: a smaller page cannot fix a bad token", requests)
	}
}

func TestListJobsGivesUpAfterSmallestPage(t *testing.T) {
	requests := 0
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(http.StatusBadGateway)
	})
	if _, err := c.ListJobs(context.Background(), "acme/app", 1); err == nil {
		t.Fatal("expected an error")
	}
	if requests != len(jobPageSizes) {
		t.Errorf("made %d requests, want %d (one per page size)", requests, len(jobPageSizes))
	}
}

func TestStepRan(t *testing.T) {
	at := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		name string
		step Step
		want bool
	}{
		{"ran", Step{Conclusion: "success", StartedAt: at, CompletedAt: at.Add(time.Second)}, true},
		{"failed still ran", Step{Conclusion: "failure", StartedAt: at, CompletedAt: at}, true},
		{"skipped", Step{Conclusion: "skipped", StartedAt: at, CompletedAt: at}, false},
		{"no timestamps", Step{Conclusion: "success"}, false},
	}
	for _, tt := range tests {
		if got := tt.step.Ran(); got != tt.want {
			t.Errorf("%s: Ran() = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestRecentPushRuns(t *testing.T) {
	fixture, err := os.ReadFile("testdata/runs_page.json")
	if err != nil {
		t.Fatal(err)
	}
	requests := make(chan *http.Request, 1)
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		requests <- r
		w.Write(fixture)
	})

	runs, err := c.RecentPushRuns(context.Background(), "acme/app", "main")
	if err != nil {
		t.Fatal(err)
	}
	req := <-requests
	if want := "/repos/acme/app/actions/runs"; req.URL.Path != want {
		t.Errorf("path = %q, want %q (all workflows, not one)", req.URL.Path, want)
	}
	wantQuery := map[string]string{"branch": "main", "event": "push", "status": "success", "per_page": "100"}
	for key, want := range wantQuery {
		if got := req.URL.Query().Get(key); got != want {
			t.Errorf("query %s = %q, want %q", key, got, want)
		}
	}
	if len(runs) == 0 || runs[0].Path != ".github/workflows/ci.yml" {
		t.Errorf("runs[0].Path not decoded: %+v", runs)
	}
}
