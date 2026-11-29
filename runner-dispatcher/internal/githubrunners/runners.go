// Package githubrunners lists organization-level GitHub Actions runner
// registrations so the dispatcher can detect VM slots whose runner never
// registered.
package githubrunners

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// TokenSource provides a bearer token for the GitHub API.
type TokenSource interface {
	Token(ctx context.Context) (string, error)
}

// Runner is one GitHub Actions runner registration in an organization.
type Runner struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Busy   bool   `json:"busy"`
}

// Config carries the target organization and HTTP settings.
type Config struct {
	Org        string
	Tokens     TokenSource
	BaseURL    string
	HTTPClient *http.Client
	// Timeout bounds one ListRunners call (including pagination). Defaults to 30s.
	Timeout time.Duration
}

// Client lists organization runner registrations over the GitHub REST API.
type Client struct {
	cfg Config
}

// New validates the config and returns a Client.
func New(cfg Config) (*Client, error) {
	if strings.TrimSpace(cfg.Org) == "" {
		return nil, errors.New("githubrunners: org is required")
	}
	if cfg.Tokens == nil {
		return nil, errors.New("githubrunners: token source is required")
	}
	if cfg.Timeout < 0 {
		return nil, errors.New("githubrunners: timeout must not be negative")
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 30 * time.Second
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = "https://api.github.com"
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: cfg.Timeout}
	}
	return &Client{cfg: cfg}, nil
}

// OrgFromURL extracts the organization name from a GitHub config URL such as
// https://github.com/peasant-labs.
func OrgFromURL(rawURL string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", fmt.Errorf("githubrunners: parse github-config-url %q: %w", rawURL, err)
	}
	org := strings.Trim(u.Path, "/")
	if org == "" || strings.Contains(org, "/") {
		return "", fmt.Errorf("githubrunners: github-config-url %q must point to an organization (https://github.com/<org>)", rawURL)
	}
	return org, nil
}

// ListRunners returns all runner registrations for the configured organization,
// paginating through GET /orgs/{org}/actions/runners.
func (c *Client) ListRunners(ctx context.Context) ([]Runner, error) {
	ctx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)
	defer cancel()

	token, err := c.cfg.Tokens.Token(ctx)
	if err != nil {
		return nil, fmt.Errorf("githubrunners: token: %w", err)
	}

	base := strings.TrimSuffix(c.cfg.BaseURL, "/")
	var all []Runner
	for page := 1; ; page++ {
		endpoint := fmt.Sprintf("%s/orgs/%s/actions/runners?per_page=100&page=%d", base, url.PathEscape(c.cfg.Org), page)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, fmt.Errorf("githubrunners: build request: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/vnd.github+json")

		resp, err := c.cfg.HTTPClient.Do(req)
		if err != nil {
			return nil, fmt.Errorf("githubrunners: request page %d: %w", page, err)
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		if readErr != nil {
			return nil, fmt.Errorf("githubrunners: read page %d: %w", page, readErr)
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("githubrunners: list runners returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}

		var out struct {
			TotalCount int      `json:"total_count"`
			Runners    []Runner `json:"runners"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return nil, fmt.Errorf("githubrunners: decode page %d: %w", page, err)
		}
		all = append(all, out.Runners...)
		if len(out.Runners) == 0 || len(all) >= out.TotalCount {
			break
		}
	}
	return all, nil
}
