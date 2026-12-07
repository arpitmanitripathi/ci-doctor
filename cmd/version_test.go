package cmd

import (
	"runtime/debug"
	"testing"
)

func TestResolveVersion(t *testing.T) {
	info := func(v string) func() (*debug.BuildInfo, bool) {
		return func() (*debug.BuildInfo, bool) {
			return &debug.BuildInfo{Main: debug.Module{Version: v}}, true
		}
	}
	none := func() (*debug.BuildInfo, bool) { return nil, false }

	tests := []struct {
		name      string
		linked    string
		buildInfo func() (*debug.BuildInfo, bool)
		want      string
	}{
		{"release build: set by -ldflags", "1.0.0", info("(devel)"), "1.0.0"},
		{"go install …@v1.0.0", "", info("v1.0.0"), "1.0.0"},
		{"go build in a clone", "", info("(devel)"), "dev"},
		{"go build in a clone, with git info", "", info("v0.0.0-20261207093000-abcdef123456+dirty"), "0.0.0-20261207093000-abcdef123456+dirty"},
		{"no build info", "", none, "dev"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := resolveVersion(tt.linked, tt.buildInfo); got != tt.want {
				t.Errorf("resolveVersion = %q, want %q", got, tt.want)
			}
		})
	}
}
