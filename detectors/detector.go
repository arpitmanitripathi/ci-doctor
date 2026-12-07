// Package detectors looks for known causes of a CI slowdown.
//
// Each detector checks for one cause and either reports findings or stays
// silent. Adding a cause means adding one file with a type that implements
// Detector, and listing it in All.
package detectors

import (
	"context"

	"github.com/arpitmanitripathi/ci-doctor/github"
)

// Detector looks for one known cause of a slowdown.
//
// Go interfaces are satisfied implicitly: any type with these two methods is a
// Detector. There is no "implements" keyword.
type Detector interface {
	// Name is a short, stable id such as "queue-time".
	Name() string
	// Detect returns findings, or none if this cause does not explain the
	// slowdown. An error means the detector could not check (e.g. a download
	// failed), not that it found nothing.
	Detect(ctx context.Context, in Input) ([]Finding, error)
}

// Input is everything a detector may look at. Fields are added as detectors
// need them; adding a field does not break existing detectors.
type Input struct {
	Repo string             // "owner/name"
	Fast github.WorkflowRun // last fast run, with jobs
	Slow github.WorkflowRun // first slow run, with jobs

	// Runs is every fetched run, in any order. Detectors that look at history
	// (before vs after the slowdown) split it at Slow.RunStartedAt.
	Runs []github.WorkflowRun

	// Logs holds the logs of the jobs that slowed down most. It is empty if
	// logs could not be downloaded (e.g. GitHub deleted them after 90 days).
	Logs []JobLogs

	// Files reads repository files at a commit (e.g. the Dockerfile). Nil means
	// checks that need files are skipped.
	Files FileFetcher

	// Registry looks up current image digests. Nil means no registry is
	// contacted (--no-registry).
	Registry DigestResolver
}

// Finding is one explained cause.
type Finding struct {
	Detector string   `json:"detector"` // Name() of the detector that found it
	Summary  string   `json:"summary"`  // one line: what changed
	Evidence []string `json:"evidence"` // short facts that back it up
	Fix      string   `json:"fix"`      // what to do about it
}

// All returns every detector, in the order their findings are reported.
func All() []Detector {
	return []Detector{
		QueueTime{},
		Reruns{},
		Cache{},
		RunnerImage{},
		DockerCache{},
		DockerPin{},
	}
}
