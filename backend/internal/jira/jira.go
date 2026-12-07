// Package jira is the little of Jira's REST API that sisyphus uses: read a
// ticket's status, move it, comment on it.
package jira

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
)

// ErrNotFound is a ticket that doesn't exist, or that the user can't see.
var ErrNotFound = errors.New("jira: no such ticket")

// ErrNoTransition says the ticket's workflow offers no move into the status.
var ErrNoTransition = errors.New("jira: no transition to that status")

// ponytail: any KEY-123 shape counts, so a branch like release-2 reads as RELEASE-2;
// callers that act on keys filter them by project.
var keyRE = regexp.MustCompile(`\b[A-Z][A-Z0-9]+-\d+\b`)

// Keys are the ticket keys in texts, in order, without repeats.
func Keys(texts ...string) []string {
	var keys []string
	for _, k := range keyRE.FindAllString(strings.Join(texts, " "), -1) {
		if !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	return keys
}

// Client talks to one Jira Cloud site with an API token.
type Client struct {
	URL, User, Token string
	HTTP             *http.Client
}

// FromEnv builds a client for site from JIRA_USERNAME and JIRA_API_TOKEN, taken
// from the environment, else from envFile (KEY=VALUE lines). Nil when either is missing.
func FromEnv(site, envFile string) *Client {
	get := envFileValues(envFile)
	for _, k := range []string{"JIRA_USERNAME", "JIRA_API_TOKEN"} {
		if v := os.Getenv(k); v != "" {
			get[k] = v
		}
	}
	if site == "" || get["JIRA_USERNAME"] == "" || get["JIRA_API_TOKEN"] == "" {
		return nil
	}
	return &Client{URL: strings.TrimSuffix(site, "/"), User: get["JIRA_USERNAME"], Token: get["JIRA_API_TOKEN"],
		HTTP: &http.Client{Timeout: 30 * time.Second}}
}

func envFileValues(path string) map[string]string {
	vals := map[string]string{}
	f, err := os.Open(path)
	if err != nil {
		return vals
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if k, v, ok := strings.Cut(line, "="); ok && !strings.HasPrefix(line, "#") {
			vals[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return vals
}

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.URL+path, body)
	if err != nil {
		return err
	}
	req.SetBasicAuth(c.User, c.Token)
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return ErrNotFound
	}
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("jira %s %s: %s: %s", method, path, resp.Status, strings.TrimSpace(string(msg)))
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

type status struct {
	Name     string `json:"name"`
	Category struct {
		Key string `json:"key"`
	} `json:"statusCategory"`
}

// Status is the ticket's status, and whether it is in the done category.
func (c *Client) Status(ctx context.Context, key string) (name string, done bool, err error) {
	var out struct {
		Fields struct {
			Status status `json:"status"`
		} `json:"fields"`
	}
	if err := c.do(ctx, http.MethodGet, "/rest/api/2/issue/"+url.PathEscape(key)+"?fields=status", nil, &out); err != nil {
		return "", false, err
	}
	return out.Fields.Status.Name, out.Fields.Status.Category.Key == "done", nil
}

// MoveTo takes the transition the ticket offers into the status named to.
func (c *Client) MoveTo(ctx context.Context, key, to string) error {
	path := "/rest/api/2/issue/" + url.PathEscape(key) + "/transitions"
	var out struct {
		Transitions []struct {
			ID string `json:"id"`
			To status `json:"to"`
		} `json:"transitions"`
	}
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return err
	}
	for _, t := range out.Transitions {
		if strings.EqualFold(t.To.Name, to) {
			return c.do(ctx, http.MethodPost, path, map[string]any{"transition": map[string]string{"id": t.ID}}, nil)
		}
	}
	return fmt.Errorf("%w %q on %s", ErrNoTransition, to, key)
}

// Comment adds a plain-text comment to the ticket.
func (c *Client) Comment(ctx context.Context, key, text string) error {
	return c.do(ctx, http.MethodPost, "/rest/api/2/issue/"+url.PathEscape(key)+"/comment", map[string]string{"body": text}, nil)
}
