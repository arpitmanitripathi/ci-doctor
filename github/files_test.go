package github

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

const testSHA = "4242424242424242424242424242424242424242"

func TestFileContent(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != "/repos/acme/app/contents/docker/my%20app/Dockerfile" {
			t.Errorf("path = %s", r.URL.EscapedPath())
		}
		if r.URL.Query().Get("ref") != testSHA {
			t.Errorf("ref = %q", r.URL.Query().Get("ref"))
		}
		if r.Header.Get("Accept") != "application/vnd.github.raw+json" {
			t.Errorf("Accept = %q, want the raw media type", r.Header.Get("Accept"))
		}
		w.Write([]byte("FROM rust:1-bookworm\n"))
	})

	got, err := c.FileContent(context.Background(), "acme/app", "docker/my app/Dockerfile", testSHA)
	if err != nil || string(got) != "FROM rust:1-bookworm\n" {
		t.Errorf("got %q, %v", got, err)
	}
}

func TestFileContentErrors(t *testing.T) {
	requests := 0
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		requests++
		switch {
		case strings.Contains(r.URL.Path, "missing"):
			http.NotFound(w, r)
		default:
			w.Write(make([]byte, maxFileSize+1))
		}
	})
	ctx := context.Background()

	if _, err := c.FileContent(ctx, "acme/app", "missing/Dockerfile", testSHA); !errors.Is(err, ErrNotFound) ||
		!strings.Contains(err.Error(), "missing/Dockerfile at commit 4242424") {
		t.Errorf("missing file: err = %v, want ErrNotFound naming the path and commit", err)
	}
	if _, err := c.FileContent(ctx, "acme/app", "big/Dockerfile", testSHA); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("big file: err = %v, want a size error", err)
	}

	before := requests
	for _, p := range []string{"../secret", "/etc/passwd", "a/../../b", "x?ref=main"} {
		if _, err := c.FileContent(ctx, "acme/app", p, testSHA); err == nil {
			t.Errorf("path %q was accepted", p)
		}
	}
	if _, err := c.FileContent(ctx, "acme/app", "Dockerfile", "main"); err == nil {
		t.Error("a branch name instead of a commit SHA was accepted")
	}
	if requests != before {
		t.Errorf("unsafe input still sent %d requests; it must be refused before any request", requests-before)
	}
}

func TestValidFilePath(t *testing.T) {
	tests := map[string]bool{
		"Dockerfile":            true,
		"docker/Dockerfile":     true,
		"test/multi.Dockerfile": true,
		"":                      false,
		"/Dockerfile":           false,
		"../Dockerfile":         false,
		"a/../Dockerfile":       false,
		"./Dockerfile":          false, // callers strip "./" first
		"a//Dockerfile":         false,
		"a/Dockerfile/":         false,
		"Dockerfile?ref=x":      false,
		"Dockerfile#x":          false,
		`docker\..\..\x`:        false,
	}
	for p, want := range tests {
		if got := ValidFilePath(p); got != want {
			t.Errorf("ValidFilePath(%q) = %v, want %v", p, got, want)
		}
	}
}
