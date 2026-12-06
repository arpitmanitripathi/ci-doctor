package registry

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

var testDigest = "sha256:" + strings.Repeat("ab", 32)

// fakeRegistry starts an HTTPS registry and returns a client that treats it as
// docker.io. handler serves every request.
func fakeRegistry(t *testing.T, handler http.HandlerFunc) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewTLSServer(handler)
	t.Cleanup(srv.Close)

	c := NewClient()
	transport := srv.Client().Transport // trusts the test certificate
	c.http.Transport = transport
	c.registries = map[string]string{"docker.io": strings.TrimPrefix(srv.URL, "https://")}
	return c, srv
}

// otherHost is a server that must never be contacted. It counts requests.
func otherHost(t *testing.T) (*httptest.Server, *atomic.Int32) {
	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func TestDigestWithoutAuth(t *testing.T) {
	c, _ := fakeRegistry(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead || r.URL.Path != "/v2/library/rust/manifests/1-bookworm" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if !strings.HasPrefix(r.Header.Get("Accept"), "application/vnd.oci.image.index.v1+json") {
			t.Errorf("Accept = %q: must ask for the multi-platform index first", r.Header.Get("Accept"))
		}
		if r.Header.Get("Authorization") != "" {
			t.Errorf("sent Authorization %q without being asked", r.Header.Get("Authorization"))
		}
		w.Header().Set("Docker-Content-Digest", testDigest)
	})

	got, err := c.Digest(context.Background(), "docker.io/library/rust:1-bookworm")
	if err != nil || got != testDigest {
		t.Errorf("got %q, %v", got, err)
	}
}

func TestDigestWithAnonymousToken(t *testing.T) {
	var srvURL string
	c, srv := fakeRegistry(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/token":
			if r.URL.Query().Get("scope") != "repository:library/rust:pull" || r.URL.Query().Get("service") != "fake" {
				t.Errorf("token query = %s", r.URL.RawQuery)
			}
			w.Write([]byte(`{"token": "anon-123"}`))
		case r.Header.Get("Authorization") == "Bearer anon-123":
			w.Header().Set("Docker-Content-Digest", testDigest)
		default:
			w.Header().Set("WWW-Authenticate",
				`Bearer realm="`+srvURL+`/token",service="fake",scope="repository:library/rust:pull"`)
			w.WriteHeader(http.StatusUnauthorized)
		}
	})
	srvURL = srv.URL

	got, err := c.Digest(context.Background(), "docker.io/library/rust:1-bookworm")
	if err != nil || got != testDigest {
		t.Errorf("got %q, %v", got, err)
	}
}

func TestDigestRefusesTokenFromAnotherHost(t *testing.T) {
	evil, hits := otherHost(t)
	c, _ := fakeRegistry(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="`+evil.URL+`/token",service="x",scope="y"`)
		w.WriteHeader(http.StatusUnauthorized)
	})

	if _, err := c.Digest(context.Background(), "docker.io/library/rust:1"); err == nil {
		t.Error("expected an error")
	}
	if hits.Load() != 0 {
		t.Errorf("the other host received %d requests; it must receive none", hits.Load())
	}
}

func TestDigestDoesNotFollowRedirects(t *testing.T) {
	evil, hits := otherHost(t)
	c, _ := fakeRegistry(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, evil.URL+"/v2/library/rust/manifests/1", http.StatusTemporaryRedirect)
	})

	if _, err := c.Digest(context.Background(), "docker.io/library/rust:1"); err == nil {
		t.Error("expected an error")
	}
	if hits.Load() != 0 {
		t.Errorf("the redirect target received %d requests; it must receive none", hits.Load())
	}
}

func TestDigestRefusesUntrustedInputBeforeAnyRequest(t *testing.T) {
	var hits atomic.Int32
	c, _ := fakeRegistry(t, func(w http.ResponseWriter, r *http.Request) { hits.Add(1) })

	tests := []struct {
		image   string
		wantErr error // nil: any error
	}{
		{"internal-host:5000/app:latest", ErrNotAllowed},
		{"169.254.169.254/latest:meta", ErrNotAllowed},
		{"localhost/app:1", ErrNotAllowed},
		{"docker.io/library/../../admin:1", nil},
		{"docker.io/Library/Rust:1", nil}, // repository names are lowercase
		{"docker.io/library/rust:1/../x", nil},
		{"docker.io/library/rust", nil}, // no tag
		{"docker.io/library/rust:" + strings.Repeat("x", 200), nil},
	}
	for _, tt := range tests {
		_, err := c.Digest(context.Background(), tt.image)
		if err == nil || tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
			t.Errorf("%q: err = %v, want %v", tt.image, err, tt.wantErr)
		}
	}
	if hits.Load() != 0 {
		t.Errorf("refused input still sent %d requests", hits.Load())
	}
}

func TestDigestBadAnswers(t *testing.T) {
	tests := []struct {
		name    string
		handler http.HandlerFunc
	}{
		{"not found", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotFound) }},
		{"server error", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusBadGateway) }},
		{"no digest header", func(w http.ResponseWriter, r *http.Request) {}},
		{"malformed digest", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Docker-Content-Digest", "sha256:../../x")
		}},
		{"basic auth only", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("WWW-Authenticate", `Basic realm="registry"`)
			w.WriteHeader(http.StatusUnauthorized)
		}},
		{"realm over plain http", func(w http.ResponseWriter, r *http.Request) {
			u, _ := url.Parse("http://" + r.Host + "/token")
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+u.String()+`"`)
			w.WriteHeader(http.StatusUnauthorized)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := fakeRegistry(t, tt.handler)
			if d, err := c.Digest(context.Background(), "docker.io/library/rust:1"); err == nil {
				t.Errorf("got digest %q, want an error", d)
			}
		})
	}
}

func TestAnonymousTokenReplies(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
		wantOK bool
	}{
		{"token", 200, `{"token": "t1"}`, true},
		{"access_token (other registries)", 200, `{"access_token": "t1"}`, true},
		{"empty", 200, `{}`, false},
		{"not JSON", 200, `<html>`, false},
		{"refused", 403, `{"token": "t1"}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var srvURL string
			c, srv := fakeRegistry(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/token":
					w.WriteHeader(tt.status)
					w.Write([]byte(tt.body))
				case r.Header.Get("Authorization") == "Bearer t1":
					w.Header().Set("Docker-Content-Digest", testDigest)
				default:
					w.Header().Set("WWW-Authenticate", `Bearer realm="`+srvURL+`/token"`)
					w.WriteHeader(http.StatusUnauthorized)
				}
			})
			srvURL = srv.URL
			_, err := c.Digest(context.Background(), "docker.io/library/rust:1")
			if (err == nil) != tt.wantOK {
				t.Errorf("err = %v, want ok=%v", err, tt.wantOK)
			}
		})
	}
}

func TestDigestMissingImageMessage(t *testing.T) {
	var srvURL string
	c, srv := fakeRegistry(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			w.Write([]byte(`{"token": "anon"}`))
			return
		}
		// Like Docker Hub: 401 even with a valid token when the image does not exist.
		w.Header().Set("WWW-Authenticate", `Bearer realm="`+srvURL+`/token"`)
		w.WriteHeader(http.StatusUnauthorized)
	})
	srvURL = srv.URL
	_, err := c.Digest(context.Background(), "docker.io/library/nope:1")
	if err == nil || !strings.Contains(err.Error(), "not found on docker.io, or it is private") {
		t.Errorf("err = %v, want a not-found message", err)
	}
}
