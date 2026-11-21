package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixture(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture-token" {
			t.Error("Missing OneDev bearer authentication")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("fixture-token\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("T3_ONEDEV_URL", server.URL)
	t.Setenv("T3_ONEDEV_TOKEN_FILE", token)
	t.Setenv("T3_ONEDEV_PROJECT_PREFIX", "")
	t.Setenv("T3_ONEDEV_REAL_TEA", "")
	return server.URL
}

func invoke(t *testing.T, args ...string) (stdout, stderr string) {
	t.Helper()
	var out, diag bytes.Buffer
	if exit := run(args, strings.NewReader(""), &out, &diag); exit != 0 {
		t.Fatalf("Command returned %d: %s", exit, diag.String())
	}
	return out.String(), diag.String()
}

func request(t *testing.T, method, target string) (stdout, stderr string) {
	t.Helper()
	return invoke(t, "api", "--include", "--login", adapterLogin, "--repo", "team/repo", "--method", method, target)
}

func TestDiscoveryAndNestedProject(t *testing.T) {
	base := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/~api/users/me":
			w.Write([]byte(`{"name":"operator","fullName":"Fixture Operator"}`))
		case "/~api/projects/ids/group/team/repo":
			w.Write([]byte("7"))
		case "/~api/projects/7":
			w.Write([]byte(`{"id":7,"path":"group/team/repo","codeManagement":true,"issueManagement":true}`))
		case "/~api/projects/7/clone-url":
			w.Write([]byte(`{"http":"https://git.example/group/team/repo","ssh":"ssh://git@git.example/group/team/repo"}`))
		case "/~api/repositories/7/default-branch":
			w.Write([]byte("main"))
		default:
			t.Errorf("Unexpected REST path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	t.Setenv("T3_ONEDEV_PROJECT_PREFIX", "group")
	out, _ := invoke(t, "login", "status", "--output", "json")
	var logins []map[string]string
	if err := json.Unmarshal([]byte(out), &logins); err != nil || len(logins) != 1 {
		t.Fatalf("Invalid discovery output: %s (%v)", out, err)
	}
	if logins[0]["url"] != base+"/group" || logins[0]["user"] != "operator" || logins[0]["valid"] != "true" {
		t.Fatalf("Unexpected login: %v", logins[0])
	}
	out, diag := request(t, "GET", base+"/group/api/v1/repos/team/repo")
	var repo map[string]any
	if !strings.Contains(diag, "HTTP/1.1 200") || json.Unmarshal([]byte(out), &repo) != nil ||
		repo["default_branch"] != "main" || repo["html_url"] != base+"/group/team/repo" ||
		repo["clone_url"] != "https://git.example/group/team/repo" {
		t.Fatalf("Unexpected repository response: %s %s", diag, out)
	}
}

func TestRefusesAmbiguousCommentsAndForeignAPI(t *testing.T) {
	base := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/~api/projects/ids/team/repo":
			w.Write([]byte("7"))
		case "/~api/issues":
			w.Write([]byte(`[{"id":24,"number":1,"projectId":7}]`))
		case "/~api/pulls":
			w.Write([]byte(`[{"id":96,"number":1,"targetProjectId":7}]`))
		default:
			t.Errorf("Unexpected REST path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	_, diag := request(t, "GET", base+"/api/v1/repos/team/repo/issues/1/comments")
	if !strings.Contains(diag, "HTTP/1.1 409") {
		t.Fatalf("Expected an issue/PR collision: %s", diag)
	}
	_, diag = request(t, "GET", "https://foreign.example/api/v1/user")
	if !strings.Contains(diag, "HTTP/1.1 400") {
		t.Fatalf("Expected a foreign API request rejection: %s", diag)
	}
}

func TestDoesNotForwardTokenOnRedirect(t *testing.T) {
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("Adapter followed a REST redirect")
	}))
	defer redirect.Close()
	base := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, redirect.URL, http.StatusTemporaryRedirect)
	})
	_, diag := request(t, "GET", base+"/api/v1/user")
	if !strings.Contains(diag, "HTTP/1.1 502") {
		t.Fatalf("Expected an upstream error for redirect: %s", diag)
	}
}

func TestPaginationAndProjectScopedCommitQuery(t *testing.T) {
	const sha = "1111111111111111111111111111111111111111"
	server := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		switch r.URL.Path {
		case "/~api/projects/ids/team/repo":
			w.Write([]byte("7"))
		case "/~api/pulls":
			expected := `"Target Project" is "team/repo" and open and "Source Branch" is "topic/x" order by "Last Activity Date" desc, "Number" desc`
			if query.Get("query") != expected || query.Get("offset") != "5" || query.Get("count") != "5" {
				t.Errorf("Unexpected pull query: %s", r.URL.RawQuery)
			}
			w.Write([]byte("[]"))
		case "/~api/builds":
			expected := `"Commit" is "team/repo:` + sha + `" order by "Number" desc`
			if query.Get("query") != expected {
				t.Errorf("Unexpected build query: %s", r.URL.RawQuery)
			}
			w.Write([]byte(`[{"id":80,"number":12,"jobName":"build","status":"SUCCESSFUL","submitDate":"2026-11-21T09:02:20Z"}]`))
		default:
			t.Errorf("Unexpected REST path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	_, diag := request(t, "GET", server+"/api/v1/repos/team/repo/pulls?head=topic%2Fx&limit=5&page=2")
	if !strings.Contains(diag, "HTTP/1.1 200") {
		t.Fatalf("Expected a successful pull list: %s", diag)
	}
	out, diag := request(t, "GET", server+"/api/v1/repos/team/repo/statuses/"+sha)
	var statuses []map[string]any
	if !strings.Contains(diag, "HTTP/1.1 200") || json.Unmarshal([]byte(out), &statuses) != nil ||
		len(statuses) != 1 || statuses[0]["status"] != "success" ||
		statuses[0]["target_url"] != server+"/team/repo/~builds/12" {
		t.Fatalf("Unexpected build status: %s %s", diag, out)
	}
}
