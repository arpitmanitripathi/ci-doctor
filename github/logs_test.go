package github

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// logServers starts a fake API and a fake storage service. The API redirects
// log requests to storage, like GitHub does. It returns a client wired to both,
// and a pointer to the Authorization header that storage received.
func logServers(t *testing.T, storage http.HandlerFunc) (*Client, *string) {
	t.Helper()
	var storageAuth string

	// Storage uses HTTPS, because JobLog refuses to follow anything else.
	store := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		storageAuth = r.Header.Get("Authorization")
		storage(w, r)
	}))
	t.Cleanup(store.Close)

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			t.Errorf("API request without the token")
		}
		if r.URL.Path != "/repos/acme/app/actions/jobs/7/logs" {
			t.Errorf("path = %s", r.URL.Path)
		}
		http.Redirect(w, r, store.URL+"/logs/7?sig=SIGNATURE", http.StatusFound)
	}))
	t.Cleanup(api.Close)

	c := NewClient(testToken)
	c.baseURL = api.URL
	// store.Client() trusts the test server's self-signed certificate.
	// Keep our redirect rule on it.
	c.logClient = store.Client()
	c.logClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c, &storageAuth
}

func TestJobLogNeverSendsTheTokenToStorage(t *testing.T) {
	c, storageAuth := logServers(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("sig") != "SIGNATURE" {
			t.Errorf("signed URL was not used as given: %s", r.URL)
		}
		w.Write([]byte("2026-11-20T10:00:00.0000000Z hello\n"))
	})

	log, err := c.JobLog(context.Background(), "acme/app", 7)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log, "hello") {
		t.Errorf("log = %q", log)
	}
	if *storageAuth != "" {
		t.Errorf("storage received Authorization %q; the token must only go to the API", *storageAuth)
	}
}

func TestJobLogTooLarge(t *testing.T) {
	c, _ := logServers(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write(make([]byte, maxLogSize+1))
	})
	_, err := c.JobLog(context.Background(), "acme/app", 7)
	if !errors.Is(err, ErrLogTooLarge) {
		t.Errorf("err = %v, want ErrLogTooLarge", err)
	}
}

func TestJobLogExactlyAtLimitIsAccepted(t *testing.T) {
	c, _ := logServers(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write(make([]byte, maxLogSize))
	})
	if _, err := c.JobLog(context.Background(), "acme/app", 7); err != nil {
		t.Errorf("a log of exactly maxLogSize should be accepted: %v", err)
	}
}

func TestJobLogStorageErrorDoesNotLeakTheSignedURL(t *testing.T) {
	c, _ := logServers(t, func(w http.ResponseWriter, r *http.Request) {
		// Close the connection mid-request to cause a transport error.
		conn, _, _ := w.(http.Hijacker).Hijack()
		conn.Close()
	})
	_, err := c.JobLog(context.Background(), "acme/app", 7)
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), "SIGNATURE") {
		t.Errorf("error leaks the signed URL: %v", err)
	}
}

func TestJobLogLocationErrors(t *testing.T) {
	tests := []struct {
		name    string
		handler http.HandlerFunc
		wantErr error // nil: just any error
	}{
		{"expired (404)", func(w http.ResponseWriter, r *http.Request) {
			http.NotFound(w, r)
		}, ErrNotFound},
		{"expired (410)", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusGone)
		}, ErrNotFound},
		{"bad token", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}, ErrUnauthorized},
		{"redirect to plain http", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "http://storage.example/log", http.StatusFound)
		}, nil},
		{"redirect without location", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusFound)
		}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newTestClient(t, tt.handler)
			_, err := c.JobLog(context.Background(), "acme/app", 7)
			if err == nil {
				t.Fatal("expected an error")
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Errorf("err = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

// fixtureSteps matches testdata/job_log.txt. Like the real API, times are whole
// seconds and one step's end is often the next one's start.
func fixtureSteps() []Step {
	at := func(sec int) time.Time { return time.Date(2026, 11, 20, 10, 0, sec, 0, time.UTC) }
	return []Step{
		// Out of order on purpose: SplitLog must order by number.
		{Number: 3, Name: "Set up (composite)", Conclusion: "success", StartedAt: at(3), CompletedAt: at(10)},
		{Number: 1, Name: "Set up job", Conclusion: "success", StartedAt: at(0), CompletedAt: at(1)},
		{Number: 2, Name: "Checkout", Conclusion: "success", StartedAt: at(1), CompletedAt: at(3)},
		{Number: 4, Name: "Lint", Conclusion: "skipped", StartedAt: at(10), CompletedAt: at(10)},
		{Number: 5, Name: "Run tests", Conclusion: "success", StartedAt: at(10), CompletedAt: at(40)},
		// Like real logs: the last three steps all run within one second.
		{Number: 6, Name: "Post Set up (composite)", Conclusion: "success", StartedAt: at(41), CompletedAt: at(41)},
		{Number: 7, Name: "Post Checkout", Conclusion: "success", StartedAt: at(41), CompletedAt: at(41)},
		{Number: 8, Name: "Complete job", Conclusion: "success", StartedAt: at(41), CompletedAt: at(41)},
	}
}

func TestSplitLog(t *testing.T) {
	raw, err := os.ReadFile("testdata/job_log.txt")
	if err != nil {
		t.Fatal(err)
	}
	got := SplitLog(string(raw), fixtureSteps())

	want := map[int][]string{
		1: { // the BOM is gone from the first line
			"Current runner version: '2.338.2'",
			"##[group]Runner Image",
			"Image: ubuntu-24.04",
			"Version: 20261101.1.0",
			"##[endgroup]",
			"Complete job name: test", // boundary second, but no opening line yet: stays
		},
		2: {"##[group]Run actions/checkout@v4", "with:", "##[endgroup]", "Syncing repository: acme/app"},
		3: {
			"##[group]Run ./.github/actions/setup",
			"##[endgroup]",
			"##[start-action display=Install Go;id=go]",
			"##[group]Run actions/setup-go@v5", // inside a composite action: same step
			"Successfully set up Go",
			"##[end-action id=go;outcome=success]",
			"##[start-action display=Cache;id=cache]",
			"##[group]Run actions/cache@v4", // in step 5's start second, but inside a composite: stays
			"Cache restored successfully",
			"##[end-action id=cache;outcome=success]",
		},
		// 4 was skipped: no lines.
		5: {
			"##[group]Run go test ./...",
			"##[endgroup]",
			"ok  example.com/app  1.2s",  // color codes and \r removed
			"a line without a timestamp", // stays with the line before it
			"PASS",
		},
		6: {
			"Post job cleanup.",
			"##[start-action display=Cache;id=cache]",
			"Post job cleanup.", // inner action's cleanup: same step
			"Cache saved successfully",
			"##[end-action id=cache;outcome=success]",
			"##[start-action display=Install Go;id=go]",
			"Post job cleanup.",
			"##[end-action id=go;outcome=success]",
		},
		7: {"Post job cleanup.", "Removing credentials"},
		8: {"Cleaning up orphan processes"},
	}

	for n, lines := range want {
		if !slices.Equal(got[n], lines) {
			t.Errorf("step %d:\n got  %q\n want %q", n, got[n], lines)
		}
	}
	if len(got) != len(want) {
		t.Errorf("got steps %v, want %d steps", keys(got), len(want))
	}
}

func TestSplitLogWithoutSteps(t *testing.T) {
	if got := SplitLog("2026-11-20T10:00:00Z hello", nil); len(got) != 0 {
		t.Errorf("got %v, want nothing", got)
	}
}

func TestParseLogLine(t *testing.T) {
	ts, text, ok := parseLogLine("2026-11-20T10:00:05.1234567Z hello world")
	if !ok || text != "hello world" || ts.Nanosecond() != 123456700 {
		t.Errorf("got %v %q %v", ts, text, ok)
	}
	if _, text, ok := parseLogLine("no timestamp here"); ok || text != "no timestamp here" {
		t.Errorf("got %q %v, want the whole line and ok=false", text, ok)
	}
}

func keys(m map[int][]string) []int {
	var ks []int
	for k := range m {
		ks = append(ks, k)
	}
	slices.Sort(ks)
	return ks
}
