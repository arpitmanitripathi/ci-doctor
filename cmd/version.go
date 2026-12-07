package cmd

import (
	"runtime/debug"
	"strings"
)

// version is set when a release is built (see .goreleaser.yaml):
//
//	go build -ldflags "-X github.com/arpitmanitripathi/ci-doctor/cmd.version=1.0.0"
//
// "-X" overwrites a string variable at link time. It only works on a package
// level var, not a const.
var version string

// versionString is what --version prints. Builds made with
// "go install …@v1.0.0" do not go through the release, so the version Go
// records in every binary (the build info) is used instead.
func versionString() string {
	return resolveVersion(version, debug.ReadBuildInfo)
}

// resolveVersion takes the build info reader as a parameter so tests can fake it.
func resolveVersion(linked string, buildInfo func() (*debug.BuildInfo, bool)) string {
	if linked != "" {
		return linked
	}
	// "(devel)" means built from a local checkout without a version.
	if bi, ok := buildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return strings.TrimPrefix(bi.Main.Version, "v") // v1.0.0 → 1.0.0, like the release
	}
	return "dev"
}
