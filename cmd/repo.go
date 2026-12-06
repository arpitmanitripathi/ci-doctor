package cmd

import (
	"context"
	"errors"
	"net/url"
	"os/exec"
	"strings"
)

var errNoRepo = errors.New("could not detect the repository: run ci-doctor inside a clone of a GitHub repository, or pass --repo owner/name")

// detectRepo reads "owner/name" from the origin remote of the git repository
// in the current directory.
func detectRepo(ctx context.Context) (string, error) {
	out, err := exec.CommandContext(ctx, "git", "remote", "get-url", "origin").Output()
	if err != nil {
		return "", errNoRepo // not a git repository, no origin, or git not installed
	}
	repo, ok := repoFromRemote(string(out))
	if !ok {
		// Never include the remote URL in the message: HTTPS remotes can contain
		// a token, e.g. https://x-access-token:SECRET@github.com/owner/name.
		return "", errNoRepo
	}
	return repo, nil
}

// repoFromRemote extracts "owner/name" from a GitHub remote URL:
//
//	https://github.com/owner/name.git
//	git@github.com:owner/name.git      (scp-like SSH syntax)
//	ssh://git@github.com/owner/name.git
//
// ok is false for other hosts and for anything that is not a valid owner/name.
func repoFromRemote(remote string) (repo string, ok bool) {
	remote = strings.TrimSpace(remote)

	var path string
	if rest, found := strings.CutPrefix(remote, "git@github.com:"); found {
		path = rest
	} else {
		u, err := url.Parse(remote)
		if err != nil {
			return "", false
		}
		if u.Scheme != "https" && u.Scheme != "ssh" && u.Scheme != "git" {
			return "", false
		}
		if !strings.EqualFold(u.Hostname(), "github.com") {
			return "", false
		}
		path = u.Path
	}

	path = strings.Trim(path, "/")
	path = strings.TrimSuffix(path, ".git")
	if !validRepo(path) {
		return "", false
	}
	return path, true
}
