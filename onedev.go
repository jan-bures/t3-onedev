package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const maxBody = 8_000_000

type client struct {
	base    string
	prefix  string
	sshHost string
	token   string
	closed  []string
	http    *http.Client
}

func loadClient() (*client, error) {
	raw, file := os.Getenv("T3_ONEDEV_URL"), os.Getenv("T3_ONEDEV_TOKEN_FILE")
	if raw == "" && file == "" {
		return nil, nil
	}
	base, err := url.Parse(strings.TrimRight(raw, "/"))
	if err != nil || base.Hostname() == "" || base.User != nil || base.RawQuery != "" ||
		base.ForceQuery || base.Fragment != "" || file == "" ||
		(base.Scheme != "https" && !(base.Scheme == "http" && loopback(base.Hostname()))) {
		return nil, fmt.Errorf("Configure T3_ONEDEV_URL with an HTTPS OneDev URL (HTTP is allowed on loopback) and set T3_ONEDEV_TOKEN_FILE.")
	}
	prefix := strings.Trim(os.Getenv("T3_ONEDEV_PROJECT_PREFIX"), "/")
	if prefix != "" && !validPath(prefix) {
		return nil, fmt.Errorf("T3_ONEDEV_PROJECT_PREFIX is invalid.")
	}
	reader, err := os.Open(file)
	if err != nil {
		return nil, fmt.Errorf("Could not open the OneDev token file.")
	}
	defer reader.Close()
	token, err := io.ReadAll(io.LimitReader(reader, 8193))
	if err != nil || len(token) > 8192 || strings.TrimSpace(string(token)) == "" {
		return nil, fmt.Errorf("The OneDev token file is empty or unreadable.")
	}
	closed := []string{}
	for _, name := range strings.Split(os.Getenv("T3_ONEDEV_CLOSED_STATES"), ",") {
		if name = strings.TrimSpace(name); name != "" {
			closed = append(closed, name)
		}
	}
	if len(closed) == 0 {
		closed = []string{"Closed"}
	}
	return &client{
		base: base.String(), prefix: prefix, token: strings.TrimSpace(string(token)),
		sshHost: os.Getenv("T3_ONEDEV_SSH_HOST"), closed: closed,
		http: &http.Client{
			Timeout: 12 * time.Second,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

func loopback(host string) bool {
	return strings.EqualFold(host, "localhost") || (net.ParseIP(host) != nil && net.ParseIP(host).IsLoopback())
}

func (c *client) loginURL() string {
	if c.prefix == "" {
		return c.base
	}
	return c.base + "/" + escapedPath(c.prefix)
}

func validPath(path string) bool {
	for _, part := range strings.Split(path, "/") {
		if part == "" || part == "." || part == ".." || strings.ContainsAny(part, "\\\x00\r\n") {
			return false
		}
	}
	return true
}

func escapedPath(path string) string {
	parts := strings.Split(path, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}

func (c *client) call(method, path string, query url.Values, body any, target any) error {
	var payload io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		payload = bytes.NewReader(data)
	}
	endpoint := c.base + "/~api/" + path
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	req, err := http.NewRequest(method, endpoint, payload)
	if err != nil {
		return problem(502, "Could not construct the OneDev REST request.")
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return problem(502, "Could not reach OneDev. Check its URL, certificate and network connection.")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		code := resp.StatusCode
		if code < 400 {
			code = 502
		}
		return problem(code, fmt.Sprintf("OneDev returned HTTP %d for %s %s.", resp.StatusCode, method, routeName(path)))
	}
	if target == nil || resp.StatusCode == http.StatusNoContent {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil || len(raw) > maxBody {
		return problem(502, "Could not read the OneDev response within the size limit.")
	}
	// JAX-RS writes String results directly even with an application/json media type.
	if result, ok := target.(*string); ok && !json.Valid(raw) {
		*result = strings.TrimSpace(string(raw))
		return nil
	}
	if json.Unmarshal(raw, target) != nil {
		return problem(502, fmt.Sprintf("OneDev returned an unexpected response for %s %s.", method, routeName(path)))
	}
	return nil
}

func routeName(path string) string { return strings.SplitN(path, "/", 2)[0] }

type user struct {
	Name     string
	FullName string
}

func (u user) forgejo() any {
	if u.Name == "" {
		return nil
	}
	return object{"login": u.Name, "full_name": u.FullName}
}

func (c *client) me() (user, error) {
	var account user
	err := c.call("GET", "users/me", nil, nil, &account)
	if err == nil && account.Name == "" {
		err = problem(502, "OneDev did not identify the authenticated account.")
	}
	return account, err
}

func (c *client) actor(id int64) (any, error) {
	if id <= 0 {
		return nil, nil
	}
	var account user
	err := c.call("GET", fmt.Sprintf("users/%d", id), nil, nil, &account)
	switch statusOf(err) {
	case 401, 403, 404:
		return nil, nil
	default:
		return account.forgejo(), err
	}
}

type project struct {
	ID              int64
	Path            string
	CodeManagement  bool
	IssueManagement bool
	Maintenance     bool
}

func (c *client) projectID(path string) (int64, error) {
	if !validPath(path) {
		return 0, problem(400, "Invalid OneDev project path.")
	}
	var id int64
	err := c.call("GET", "projects/ids/"+escapedPath(path), nil, nil, &id)
	if err == nil && id <= 0 {
		err = problem(502, "OneDev did not return a project ID.")
	}
	return id, err
}

func (c *client) project(id int64) (project, error) {
	var p project
	err := c.call("GET", fmt.Sprintf("projects/%d", id), nil, nil, &p)
	if err == nil && (p.ID != id || !validPath(p.Path)) {
		err = problem(502, "OneDev did not return the requested project.")
	}
	return p, err
}

func (c *client) cloneURLs(id int64) (httpURL, sshURL string, err error) {
	var urls struct{ HTTP, SSH string }
	err = c.call("GET", fmt.Sprintf("projects/%d/clone-url", id), nil, nil, &urls)
	if err == nil && urls.HTTP == "" {
		err = problem(502, "OneDev did not return a Git clone URL.")
	}
	return urls.HTTP, urls.SSH, err
}

func (c *client) projectPath(repo string) string {
	if c.prefix != "" {
		return c.prefix + "/" + repo
	}
	return repo
}

func (c *client) repository(projectPath string, id int64) (object, error) {
	repo, err := c.project(id)
	if err != nil {
		return nil, err
	}
	httpURL, sshURL, err := c.cloneURLs(id)
	if err != nil {
		return nil, err
	}
	var branch string
	if repo.CodeManagement {
		if err := c.call("GET", fmt.Sprintf("repositories/%d/default-branch", id), nil, nil, &branch); err != nil {
			return nil, err
		}
	}
	return object{
		"full_name": projectPath, "clone_url": httpURL, "ssh_url": sshURL, "default_branch": branch,
		"html_url": c.base + "/" + escapedPath(repo.Path), "has_issues": repo.IssueManagement,
		"archived":    repo.Maintenance,
		"permissions": object{"push": false, "admin": false},
	}, nil
}

func quote(value string) string {
	return "\"" + strings.NewReplacer("\\", "\\\\", "\"", "\\\"").Replace(value) + "\""
}

func is(field, value string) string { return quote(field) + " is " + quote(value) }

func paged(query string, offset, count int) url.Values {
	return url.Values{"query": {query}, "offset": {strconv.Itoa(offset)}, "count": {strconv.Itoa(count)}}
}

func pagination(q url.Values) (int, int, error) {
	limit, page := 50, 1
	for key, value := range map[string]*int{"limit": &limit, "page": &page} {
		if raw := q.Get(key); raw != "" {
			number, err := strconv.Atoi(raw)
			if err != nil || number < 1 || number > 100_000 || (key == "limit" && number > 100) {
				return 0, 0, problem(400, "Invalid page or limit.")
			}
			*value = number
		}
	}
	return (page - 1) * limit, limit, nil
}
