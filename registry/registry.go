// Package registry looks up the digest an image tag points to, in a public
// container registry.
//
// Image names come from a repository's Dockerfile, which is untrusted input.
// To make sure a Dockerfile cannot make ci-doctor send requests to any host it
// likes (for example a machine on the user's private network), only well-known
// public registries are contacted, over HTTPS, without following redirects,
// and never with the GitHub token.
package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// ErrNotAllowed means the image is not on a registry ci-doctor will contact.
var ErrNotAllowed = errors.New("registry not on the list of public registries ci-doctor contacts")

// publicRegistries maps the host in an image name to the host serving its API.
var publicRegistries = map[string]string{
	"docker.io":         "registry-1.docker.io",
	"ghcr.io":           "ghcr.io",
	"gcr.io":            "gcr.io",
	"quay.io":           "quay.io",
	"mcr.microsoft.com": "mcr.microsoft.com",
	"public.ecr.aws":    "public.ecr.aws",
}

// tokenHosts lists where an API host may send us for an anonymous token,
// besides itself.
var tokenHosts = map[string]string{
	"registry-1.docker.io": "auth.docker.io",
}

// manifestTypes asks for a multi-platform index first, so the digest matches
// the one BuildKit resolves and the pin works on every platform.
const manifestTypes = "application/vnd.oci.image.index.v1+json, " +
	"application/vnd.docker.distribution.manifest.list.v2+json, " +
	"application/vnd.docker.distribution.manifest.v2+json, " +
	"application/vnd.oci.image.manifest.v1+json"

// Docker's reference grammar, simplified: lowercase path components separated
// by "/", and a tag of up to 128 word characters, dots and dashes.
var (
	repoName  = regexp.MustCompile(`^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)*$`)
	tagName   = regexp.MustCompile(`^\w[\w.-]{0,127}$`)
	digestRef = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	authParam = regexp.MustCompile(`(\w+)="([^"]*)"`)
)

// Client looks up digests.
type Client struct {
	http       *http.Client
	registries map[string]string // image host → API host; replaced in tests
}

// NewClient returns a Client that only contacts the public registries above.
func NewClient() *Client {
	return &Client{
		http: &http.Client{
			Timeout: 15 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse // never follow a redirect to another host
			},
		},
		registries: publicRegistries,
	}
}

// Digest returns the digest the tag of image points to now, e.g.
// "docker.io/library/rust:1-bookworm" → "sha256:…". image must be in the full
// form BuildKit prints (registry host, path, and tag).
func (c *Client) Digest(ctx context.Context, image string) (string, error) {
	host, rest, _ := strings.Cut(image, "/")
	i := strings.LastIndex(rest, ":")
	if i < 0 {
		return "", fmt.Errorf("image %q has no tag", image)
	}
	repo, tag := rest[:i], rest[i+1:]
	if !repoName.MatchString(repo) || !tagName.MatchString(tag) {
		return "", fmt.Errorf("image %q is not a valid image name", image)
	}
	apiHost, ok := c.registries[host]
	if !ok {
		return "", fmt.Errorf("%w: %s", ErrNotAllowed, host)
	}

	manifestURL := "https://" + apiHost + "/v2/" + repo + "/manifests/" + tag
	resp, err := c.head(ctx, manifestURL, "")
	if err != nil {
		return "", err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		// Public images still need a free anonymous token on some registries.
		token, err := c.anonymousToken(ctx, apiHost, resp.Header.Get("WWW-Authenticate"))
		if err != nil {
			return "", err
		}
		if resp, err = c.head(ctx, manifestURL, token); err != nil {
			return "", err
		}
	}
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusUnauthorized:
		// Registries answer 401 for images that do not exist, so they do not
		// reveal which private images exist.
		return "", fmt.Errorf("%s not found on %s, or it is private", image, host)
	default:
		return "", fmt.Errorf("%s answered %s for %s", host, resp.Status, image)
	}
	digest := resp.Header.Get("Docker-Content-Digest")
	if !digestRef.MatchString(digest) {
		return "", fmt.Errorf("%s returned no valid digest for %s", host, image)
	}
	return digest, nil
}

// head sends a HEAD request: it returns the digest without downloading the
// manifest, and does not count against Docker Hub's pull limit.
func (c *Client) head(ctx context.Context, u, token string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", manifestTypes)
	req.Header.Set("User-Agent", "ci-doctor")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	resp.Body.Close() // a HEAD response has no body
	return resp, nil
}

// anonymousToken follows a challenge such as
//
//	Bearer realm="https://auth.docker.io/token",service="registry.docker.io",scope="repository:library/rust:pull"
//
// The realm comes from the server's answer, so it is checked like any other
// untrusted URL before it is used.
func (c *Client) anonymousToken(ctx context.Context, apiHost, challenge string) (string, error) {
	scheme, params, _ := strings.Cut(challenge, " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return "", fmt.Errorf("%s wants %q authentication; only anonymous tokens are supported", apiHost, scheme)
	}
	p := make(map[string]string)
	for _, m := range authParam.FindAllStringSubmatch(params, -1) {
		p[m[1]] = m[2]
	}
	realm, err := url.Parse(p["realm"])
	if err != nil || realm.Scheme != "https" || (realm.Host != apiHost && realm.Host != tokenHosts[apiHost]) {
		return "", fmt.Errorf("%s sent an unexpected token address", apiHost)
	}

	q := realm.Query()
	for _, k := range []string{"service", "scope"} {
		if p[k] != "" {
			q.Set(k, p[k])
		}
	}
	realm.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, realm.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "ci-doctor")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("getting an anonymous token from %s failed: %s", realm.Host, resp.Status)
	}

	var body struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"` // some registries use this name
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&body); err != nil {
		return "", fmt.Errorf("reading the token from %s: %w", realm.Host, err)
	}
	if body.Token == "" && body.AccessToken == "" {
		return "", fmt.Errorf("%s returned an empty token", realm.Host)
	}
	if body.Token != "" {
		return body.Token, nil
	}
	return body.AccessToken, nil
}
