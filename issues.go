package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
)

type issue struct {
	subject
	ProjectID int64
	State     string
}

func (c *client) findIssue(repo string, id, number int64) (issue, error) {
	var rows []issue
	query := is("Project", repo) + " and " + is("Number", strconv.FormatInt(number, 10))
	if err := c.call("GET", "issues", paged(query, 0, 2), nil, &rows); err != nil {
		return issue{}, err
	}
	if len(rows) == 1 && rows[0].ProjectID == id && rows[0].Number == number && rows[0].ID > 0 {
		return rows[0], nil
	}
	if len(rows) > 0 {
		return issue{}, problem(502, "OneDev returned an unexpected issue for this project and number.")
	}
	return issue{}, problem(404, "OneDev issue not found.")
}

func (c *client) issueJSON(repo string, issue issue, detail bool) (object, error) {
	var author any
	if detail {
		var err error
		author, err = c.actor(issue.SubmitterID)
		if err != nil {
			return nil, err
		}
	}
	state := "open"
	if slices.Contains(c.closed, issue.State) {
		state = "closed"
	}
	return object{
		"number": issue.Number, "title": issue.Title, "body": issue.Description, "user": author,
		"state": state, "created_at": issue.SubmitDate, "updated_at": issue.updated(),
		"html_url": c.subjectURL(repo, "issues", issue.Number), "comments": issue.CommentCount,
	}, nil
}

func (c *client) listIssues(repo string, id int64, q url.Values) ([]object, error) {
	offset, count, err := pagination(q)
	if err != nil {
		return nil, err
	}
	query := is("Project", repo)
	switch q.Get("state") {
	case "", "open":
		for _, state := range c.closed {
			query += " and " + quote("State") + " is not " + quote(state)
		}
	case "closed":
		var clauses []string
		for _, state := range c.closed {
			clauses = append(clauses, is("State", state))
		}
		query += " and (" + strings.Join(clauses, " or ") + ")"
	case "all":
	default:
		return nil, problem(400, "Unknown issue state.")
	}
	if text := q.Get("q"); text != "" {
		query += " and (" + quote("Title") + " contains " + quote(text) +
			" or " + quote("Description") + " contains " + quote(text) + ")"
	}
	if author := q.Get("created_by"); author != "" {
		query += " and submitted by " + quote(author)
	}
	if q.Get("labels") != "" || q.Get("assigned_by") != "" || q.Get("mentioned_by") != "" {
		return nil, unsupported()
	}
	sort := "Last Activity Date"
	if q.Get("sort") == "latest" {
		sort = "Submit Date"
	}
	query += " order by " + quote(sort) + " desc, " + quote("Number") + " desc"
	var rows []issue
	if err := c.call("GET", "issues", paged(query, offset, count), nil, &rows); err != nil {
		return nil, err
	}
	result := make([]object, 0, len(rows))
	for _, row := range rows {
		if row.ProjectID != id || row.ID <= 0 || row.Number <= 0 {
			return nil, problem(502, "OneDev returned an issue outside the requested project.")
		}
		item, err := c.issueJSON(repo, row, false)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, nil
}

func (c *client) issues(method, repo string, id int64, tail []string, q url.Values, body object) (any, error) {
	if len(tail) == 0 {
		switch method {
		case "GET":
			return c.listIssues(repo, id, q)
		case "POST":
			return c.createIssue(repo, id, body)
		default:
			return nil, unsupported()
		}
	}
	if method == "GET" && tail[len(tail)-1] == "reactions" {
		return []object{}, nil
	}
	number, err := numeric(tail[0])
	if err != nil {
		return nil, err
	}
	if len(tail) == 2 && tail[1] == "comments" && (method == "GET" || method == "POST") {
		return c.comments(method, repo, id, number)
	}
	if method != "GET" {
		return nil, unsupported()
	}
	issue, err := c.findIssue(repo, id, number)
	if err != nil {
		return nil, err
	}
	if len(tail) == 1 {
		return c.issueJSON(repo, issue, true)
	}
	if len(tail) == 2 && tail[1] == "timeline" {
		return []object{}, nil
	}
	return nil, unsupported()
}

func (c *client) createIssue(repo string, id int64, body object) (object, error) {
	title, _ := body["title"].(string)
	if strings.TrimSpace(title) == "" {
		return nil, problem(400, "An issue title is required.")
	}
	for key, value := range body {
		if key == "title" || key == "body" || value == nil || value == "" {
			continue
		}
		if list, ok := value.([]any); ok && len(list) == 0 {
			continue
		}
		return nil, unsupported()
	}
	fields := object{"Type": "Task", "Priority": "Normal"}
	if raw := os.Getenv("T3_ONEDEV_ISSUE_FIELDS"); raw != "" {
		fields = nil
		if json.Unmarshal([]byte(raw), &fields) != nil || fields == nil {
			return nil, problem(400, "T3_ONEDEV_ISSUE_FIELDS must be a JSON object with OneDev field names and values.")
		}
	}
	var created int64
	if err := c.call("POST", "issues", nil, object{
		"projectId": id, "title": title, "description": body["body"], "fields": fields,
	}, &created); err != nil {
		if statusOf(err) == 400 || statusOf(err) == 406 {
			return nil, problem(statusOf(err), "OneDev rejected the issue. Check the project's required fields and T3_ONEDEV_ISSUE_FIELDS.")
		}
		return nil, err
	}
	var issue issue
	if err := c.call("GET", fmt.Sprintf("issues/%d", created), nil, nil, &issue); err != nil {
		return nil, problem(502, "OneDev accepted the issue. Check OneDev before retrying.")
	}
	if issue.ID != created || issue.Number <= 0 || issue.ProjectID != id {
		return nil, problem(502, "OneDev accepted the issue but returned an unexpected result. Check OneDev before retrying.")
	}
	return c.issueJSON(repo, issue, false)
}

type comment struct {
	ID      int64
	UserID  int64
	Content string
	Date    string
}

func (c *client) comments(method, repo string, id, number int64) (any, error) {
	if method != "GET" {
		// A permission-filtered issue lookup can hide a collision. The shared
		// Forgejo write route cannot identify the intended type.
		return nil, problem(501, "Post comments in OneDev, where issues and pull requests have distinct URLs.")
	}
	issue, issueErr := c.findIssue(repo, id, number)
	pull, pullErr := c.findPull(repo, id, number)
	if issueErr != nil && statusOf(issueErr) != 404 {
		return nil, issueErr
	}
	if pullErr != nil && statusOf(pullErr) != 404 {
		return nil, pullErr
	}
	if issueErr == nil && pullErr == nil {
		return nil, problem(409, "A OneDev issue and pull request share this number. Open the conversation in OneDev.")
	}
	var path string
	switch {
	case issueErr == nil:
		path = fmt.Sprintf("issues/%d/comments", issue.ID)
	case pullErr == nil:
		path = pull.path() + "/comments"
	default:
		return nil, problem(404, "OneDev issue or pull request not found.")
	}
	var rows []comment
	if err := c.call("GET", path, nil, nil, &rows); err != nil {
		return nil, err
	}
	result := make([]object, 0, len(rows))
	for _, row := range rows {
		actor, err := c.actor(row.UserID)
		if err != nil {
			return nil, err
		}
		result = append(result, object{"id": row.ID, "user": actor, "body": row.Content, "created_at": row.Date})
	}
	return result, nil
}
