package github

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

// maxLogSize caps how much of one job log is read. Logs stay in memory only,
// and a big job can log hundreds of megabytes.
const maxLogSize = 25 << 20 // 25 MiB; "<<" shifts bits: 25 × 2^20

// ErrLogTooLarge means a job log is over maxLogSize. A cut-off log could make
// detectors draw wrong conclusions, so it is not analyzed at all.
var ErrLogTooLarge = errors.New("log is too large to analyze")

// JobLog downloads the plain-text log of one job.
//
// It takes two requests, on purpose:
//  1. Ask the API where the log is, with the token. GitHub answers with a
//     redirect to a short-lived signed URL on its storage service.
//  2. Download from that URL without the token: the signature in the URL is
//     the permission, and the token must only ever go to the GitHub API.
func (c *Client) JobLog(ctx context.Context, repo string, jobID int64) (string, error) {
	location, err := c.logLocation(ctx, repo, jobID)
	if err != nil {
		return "", err
	}
	return c.downloadLog(ctx, location)
}

func (c *Client) logLocation(ctx context.Context, repo string, jobID int64) (string, error) {
	req, err := c.newRequest(ctx, fmt.Sprintf("/repos/%s/actions/jobs/%d/logs", repo, jobID))
	if err != nil {
		return "", err
	}
	resp, err := c.logClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusFound:
		u, err := url.Parse(resp.Header.Get("Location"))
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return "", errors.New("GitHub returned an unexpected log location")
		}
		return u.String(), nil
	case http.StatusNotFound, http.StatusGone:
		// GitHub deletes logs after the repository's retention period (90 days by default).
		return "", fmt.Errorf("%w: the log has expired or was deleted", ErrNotFound)
	}
	return "", statusError(resp)
}

func (c *Client) downloadLog(ctx context.Context, location string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, location, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "ci-doctor") // and deliberately no Authorization

	resp, err := c.logClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		// A *url.Error message includes the URL, and this URL contains a
		// signature that grants access to the log. Keep only the cause.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return "", fmt.Errorf("downloading the log failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("downloading the log failed: %s", resp.Status)
	}

	// Read one byte more than the limit: if we get it, the log is too large.
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxLogSize+1))
	if err != nil {
		return "", fmt.Errorf("downloading the log failed: %w", err)
	}
	if len(body) > maxLogSize {
		return "", fmt.Errorf("%w (over %d MB)", ErrLogTooLarge, maxLogSize>>20)
	}
	return string(body), nil
}

// ansi matches terminal color codes such as "\x1b[32m", which tools like cargo
// and npm print. They would get in the way of matching text.
var ansi = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)

// SplitLog splits a job log into the lines of each step, keyed by step number.
// Timestamps and color codes are removed from the lines.
//
// Every log line starts with a timestamp, and the API gives each step's start
// and end, but only to the second. Lines are assigned to steps by time. Several
// steps often run within one second (post steps, "Complete job"), so inside a
// step's last second the next step begins at the first line that opens a step
// (see opensStep). Lines right at a boundary can still land in a neighboring step.
func SplitLog(log string, steps []Step) map[int][]string {
	steps = ranSteps(steps)
	out := make(map[int][]string)
	if len(steps) == 0 {
		return out
	}

	log = strings.TrimPrefix(log, "\ufeff") // byte order mark at the start of the file
	k := 0                                  // index of the current step
	depth := 0                              // inside how many composite-action blocks
	for _, raw := range strings.Split(log, "\n") {
		raw = strings.TrimRight(raw, "\r")
		if raw == "" {
			continue
		}
		t, text, ok := parseLogLine(raw)
		if ok {
			sec := t.Truncate(time.Second)
			// Past the end of the current step: move on.
			movedByTime := false
			for k+1 < len(steps) && sec.After(steps[k].CompletedAt) {
				k++
				movedByTime = true
			}
			// In the boundary second, the next step's opening line marks the switch.
			// Not if time already moved us: then this line opens the step we moved to.
			if !movedByTime && k+1 < len(steps) && depth == 0 && opensStep(text) && !sec.Before(steps[k+1].StartedAt) {
				k++
			}
		}
		// Composite actions (actions made of other actions) wrap each inner action
		// in start-action/end-action lines. Inside, "Run ..." and "Post job
		// cleanup." belong to the same step, so they must not open a new one.
		switch {
		case strings.HasPrefix(text, "##[start-action"):
			depth++
		case strings.HasPrefix(text, "##[end-action"):
			depth = max(depth-1, 0)
		}
		n := steps[k].Number
		out[n] = append(out[n], ansi.ReplaceAllString(text, ""))
	}
	return out
}

// opensStep reports whether a log line is the first line of a step:
// "Run ..." for run and uses steps, "Post job cleanup." for post steps, and
// "Cleaning up orphan processes" for the final "Complete job" step.
func opensStep(text string) bool {
	return strings.HasPrefix(text, "##[group]Run ") ||
		text == "Post job cleanup." ||
		text == "Cleaning up orphan processes"
}

// parseLogLine splits "2026-11-20T10:00:05.1234567Z some text" into its time
// and text. ok is false if the line has no timestamp.
func parseLogLine(line string) (t time.Time, text string, ok bool) {
	stamp, rest, _ := strings.Cut(line, " ")
	t, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		return time.Time{}, line, false
	}
	return t, rest, true
}

// ranSteps returns the steps that ran, ordered by step number.
func ranSteps(steps []Step) []Step {
	var out []Step
	for _, s := range steps {
		if s.Conclusion != "skipped" && !s.StartedAt.IsZero() && !s.CompletedAt.IsZero() {
			out = append(out, s)
		}
	}
	slices.SortFunc(out, func(a, b Step) int { return a.Number - b.Number })
	return out
}
