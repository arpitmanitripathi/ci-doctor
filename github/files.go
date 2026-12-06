package github

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
)

// maxFileSize caps files read from a repository. ci-doctor only reads small
// files such as Dockerfiles.
const maxFileSize = 1 << 20 // 1 MiB

var commitSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// FileContent returns a file from the repository as it was at commit ref.
//
// filePath often comes from a CI log, which is untrusted text, so it is checked
// before it becomes part of the request URL.
func (c *Client) FileContent(ctx context.Context, repo, filePath, ref string) ([]byte, error) {
	if !ValidFilePath(filePath) {
		return nil, fmt.Errorf("refusing unsafe file path %q", filePath)
	}
	if !commitSHA.MatchString(ref) {
		return nil, fmt.Errorf("refusing invalid commit %q", ref)
	}

	// Escape each path segment, keep the slashes: "docker/my app" → "docker/my%20app".
	segments := strings.Split(filePath, "/")
	for i, s := range segments {
		segments[i] = url.PathEscape(s)
	}
	req, err := c.newRequest(ctx, fmt.Sprintf("/repos/%s/contents/%s?ref=%s", repo, strings.Join(segments, "/"), ref))
	if err != nil {
		return nil, err
	}
	// Ask for the file itself instead of JSON with base64 content.
	req.Header.Set("Accept", "application/vnd.github.raw+json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		err := statusError(resp)
		if errors.Is(err, ErrNotFound) {
			return nil, fmt.Errorf("%w: %s at commit %.7s", ErrNotFound, filePath, ref)
		}
		return nil, err
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxFileSize {
		return nil, fmt.Errorf("%s is larger than %d KB", filePath, maxFileSize>>10)
	}
	return body, nil
}

// ValidFilePath reports whether p is a clean path inside the repository:
// relative, no "..", no empty or "." segments, no characters that would change
// the request URL. "docker/Dockerfile" is valid; "../x", "/etc/passwd",
// "a//b" and "x?ref=main" are not.
func ValidFilePath(p string) bool {
	if p == "" || path.IsAbs(p) || path.Clean(p) != p || strings.ContainsAny(p, "?#\\") {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." || seg == "." || seg == "" {
			return false
		}
	}
	return true
}
