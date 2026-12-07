package jira

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestKeys(t *testing.T) {
	got := Keys("ENG-1: fix ENG-2", "FEATURE/ENG-1-THING")
	if !slices.Equal(got, []string{"ENG-1", "ENG-2"}) {
		t.Errorf("Keys = %v", got)
	}
}

func TestClient(t *testing.T) {
	var posted []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, _ := r.BasicAuth(); u != "me" || p != "tok" {
			t.Errorf("auth = %s/%s", u, p)
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /rest/api/2/issue/ENG-1":
			w.Write([]byte(`{"fields":{"status":{"name":"In Review","statusCategory":{"key":"indeterminate"}}}}`))
		case "GET /rest/api/2/issue/ENG-1/transitions":
			w.Write([]byte(`{"transitions":[{"id":"11","to":{"name":"In Progress"}},{"id":"31","to":{"name":"Done"}}]}`))
		case "POST /rest/api/2/issue/ENG-1/transitions", "POST /rest/api/2/issue/ENG-1/comment":
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			b, _ := json.Marshal(body)
			posted = append(posted, string(b))
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	env := filepath.Join(t.TempDir(), "review.env")
	os.WriteFile(env, []byte("# secrets\nJIRA_USERNAME=me\nJIRA_API_TOKEN=\"tok\"\n"), 0o600)
	t.Setenv("JIRA_USERNAME", "")
	t.Setenv("JIRA_API_TOKEN", "")
	c := FromEnv(srv.URL, env)
	if c == nil {
		t.Fatal("no client from the env file")
	}
	ctx := context.Background()

	name, done, err := c.Status(ctx, "ENG-1")
	if err != nil || name != "In Review" || done {
		t.Errorf("Status = %q %v %v", name, done, err)
	}
	if _, _, err := c.Status(ctx, "ENG-404"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing ticket err = %v", err)
	}
	if err := c.MoveTo(ctx, "ENG-1", "done"); err != nil {
		t.Fatal(err)
	}
	if err := c.MoveTo(ctx, "ENG-1", "In Review"); !errors.Is(err, ErrNoTransition) {
		t.Errorf("no transition err = %v", err)
	}
	if err := c.Comment(ctx, "ENG-1", "hi"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(posted, []string{`{"transition":{"id":"31"}}`, `{"body":"hi"}`}) {
		t.Errorf("posted = %v", posted)
	}
	if FromEnv(srv.URL, filepath.Join(t.TempDir(), "none")) != nil {
		t.Error("client without credentials")
	}
}
