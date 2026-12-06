package cmd

import (
	"strings"
	"testing"
)

func TestRepoFromRemote(t *testing.T) {
	tests := []struct {
		remote string
		want   string // "" means not detected
	}{
		{"https://github.com/acme/app.git", "acme/app"},
		{"https://github.com/acme/app", "acme/app"},
		{"https://github.com/acme/app/", "acme/app"},
		{"https://github.com/acme/app.git\n", "acme/app"}, // git output ends with a newline
		{"git@github.com:acme/app.git", "acme/app"},
		{"git@github.com:acme/app", "acme/app"},
		{"ssh://git@github.com/acme/app.git", "acme/app"},
		{"https://GitHub.com/acme/my.app.git", "acme/my.app"},
		{"https://x-access-token:secret@github.com/acme/app.git", "acme/app"},

		{"https://gitlab.com/acme/app.git", ""},
		{"git@gitlab.com:acme/app.git", ""},
		{"https://github.com.evil.example/acme/app", ""},
		{"https://github.com/acme", ""},
		{"https://github.com/acme/app/extra", ""},
		{"https://github.com/acme/..", ""},
		{"file:///home/me/app", ""},
		{"/home/me/app", ""},
		{"", ""},
	}
	for _, tt := range tests {
		t.Run(tt.remote, func(t *testing.T) {
			got, ok := repoFromRemote(tt.remote)
			if ok != (tt.want != "") || got != tt.want {
				t.Errorf("repoFromRemote(%q) = %q, %v; want %q", tt.remote, got, ok, tt.want)
			}
		})
	}
}

func TestNoRepoErrorDoesNotLeakTheRemote(t *testing.T) {
	// The error is a fixed message; make sure nobody later adds the URL to it.
	if strings.Contains(errNoRepo.Error(), "://") || strings.Contains(errNoRepo.Error(), "@") {
		t.Errorf("errNoRepo must not contain a URL: %q", errNoRepo)
	}
}
