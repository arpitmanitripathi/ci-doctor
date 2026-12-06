package cmd

import "testing"

func TestValidRepo(t *testing.T) {
	tests := []struct {
		input string
		want  bool
	}{
		// valid
		{"cli/cli", true},
		{"acme/my.app_v2", true},
		{"some-org/repo-name", true},

		// invalid shape
		{"", false},
		{"cli", false},
		{"/app", false},
		{"acme/", false},
		{"a/b/c", false},
		{"acme app/x", false},

		// attempts to change the API path or query
		{"../../etc", false},
		{"acme/..", false},
		{"acme/.", false},
		{"acme/app?per_page=1", false},
		{"acme/app#x", false},
		{"acme/app%2F..", false},
	}

	for _, tt := range tests {
		if got := validRepo(tt.input); got != tt.want {
			t.Errorf("validRepo(%q) = %v, want %v", tt.input, got, tt.want)
		}
	}
}
