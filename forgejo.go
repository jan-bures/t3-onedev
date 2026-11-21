package main

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

func (c *client) route(method, path string, q url.Values, body object) (any, error) {
	if !validPath(path) {
		return nil, problem(400, "Invalid Forgejo API path.")
	}
	if path == "user" && method == "GET" {
		user, err := c.me()
		return user.forgejo(), err
	}
	parts := strings.Split(path, "/")
	if len(parts) < 3 || parts[0] != "repos" {
		return nil, unsupported()
	}
	repo := c.projectPath(strings.Join(parts[1:3], "/"))
	tail := parts[3:]
	id, err := c.projectID(repo)
	if err != nil {
		return nil, err
	}
	if len(tail) == 0 && method == "GET" {
		return c.repository(repo, id)
	}
	if len(tail) == 0 {
		return nil, unsupported()
	}
	switch tail[0] {
	case "pulls":
		return c.pulls(method, repo, id, tail[1:], q, body)
	case "issues":
		return c.issues(method, repo, id, tail[1:], q, body)
	case "statuses":
		if len(tail) == 2 && method == "GET" {
			return c.statuses(repo, tail[1], q)
		}
	case "branches":
		// Required job rules have no equivalent in the Forgejo branch response.
		return nil, problem(404, "OneDev branch protection is not exposed as Forgejo checks.")
	case "contents":
		if len(tail) > 1 && method == "GET" {
			return c.contents(id, strings.Join(tail[1:], "/"), q.Get("ref"))
		}
	case "git":
		if len(tail) == 3 && tail[1] == "commits" && method == "GET" {
			sha := strings.TrimSuffix(tail[2], ".diff")
			if !commitPattern.MatchString(sha) {
				return nil, problem(400, "Expected a full commit hash.")
			}
			if sha != tail[2] {
				return commitDiff(sha)
			}
			return c.commit(id, sha)
		}
	case "labels", "assignees":
		if len(tail) == 1 && method == "GET" {
			return []object{}, nil
		}
	case "issue_config":
		if len(tail) == 1 && method == "GET" {
			return object{"blank_issues_enabled": true}, nil
		}
	}
	return nil, unsupported()
}

func unsupported() error {
	return problem(501, "This Forgejo operation has no mapping in the OneDev adapter.")
}

type subject struct {
	ID           int64
	Number       int64
	Title        string
	Description  *string
	SubmitterID  int64
	SubmitDate   string
	CommentCount int
	LastActivity struct{ Date string }
}

func (s subject) updated() string {
	if s.LastActivity.Date != "" {
		return s.LastActivity.Date
	}
	return s.SubmitDate
}

type pull struct {
	subject
	TargetProjectID int64
	SourceProjectID int64
	TargetBranch    string
	SourceBranch    string
	WorkInProgress  bool
	Status          string
	CloseDate       *string
}

type pullUpdate struct {
	ID                   int64
	HeadCommitHash       string
	TargetHeadCommitHash string
	Date                 string
}

func (p pull) path() string { return fmt.Sprintf("pulls/%d", p.ID) }

func (c *client) findPull(repo string, id, number int64) (pull, error) {
	var rows []pull
	query := is("Target Project", repo) + " and " + is("Number", strconv.FormatInt(number, 10))
	if err := c.call("GET", "pulls", paged(query, 0, 2), nil, &rows); err != nil {
		return pull{}, err
	}
	if len(rows) == 1 && rows[0].TargetProjectID == id && rows[0].Number == number && rows[0].ID > 0 {
		return rows[0], nil
	}
	if len(rows) > 0 {
		return pull{}, problem(502, "OneDev returned an unexpected pull request for this project and number.")
	}
	return pull{}, problem(404, "OneDev pull request not found.")
}

func (c *client) latest(p pull) (pullUpdate, error) {
	var updates []pullUpdate
	if err := c.call("GET", p.path()+"/updates", nil, nil, &updates); err != nil {
		return pullUpdate{}, err
	}
	var latest pullUpdate
	for _, update := range updates {
		if update.Date > latest.Date || (update.Date == latest.Date && update.ID > latest.ID) {
			latest = update
		}
	}
	if !commitPattern.MatchString(latest.HeadCommitHash) || !commitPattern.MatchString(latest.TargetHeadCommitHash) {
		return pullUpdate{}, problem(502, "OneDev did not return the pull request head and target commits.")
	}
	return latest, nil
}

func forgejoRepo(path string) object {
	return object{"full_name": path, "owner": object{"login": strings.Split(path, "/")[0]}}
}

func (c *client) subjectURL(repo, kind string, number int64) string {
	return fmt.Sprintf("%s/%s/~%s/%d", c.base, escapedPath(repo), kind, number)
}

func (c *client) pullJSON(repo string, p pull, detail bool) (object, error) {
	var headRepo, author, mergedAt any
	var head, base string
	if p.SourceProjectID == p.TargetProjectID {
		headRepo = forgejoRepo(repo)
	} else if p.SourceProjectID > 0 {
		source, err := c.project(p.SourceProjectID)
		if err != nil && statusOf(err) != 401 && statusOf(err) != 403 && statusOf(err) != 404 {
			return nil, err
		}
		if err == nil {
			headRepo = forgejoRepo(source.Path)
		}
	}
	if detail {
		update, err := c.latest(p)
		if err != nil {
			return nil, err
		}
		head, base = update.HeadCommitHash, update.TargetHeadCommitHash
		author, err = c.actor(p.SubmitterID)
		if err != nil {
			return nil, err
		}
	}
	state := "closed"
	merged := strings.EqualFold(p.Status, "merged")
	if merged {
		mergedAt = p.CloseDate
	} else if strings.EqualFold(p.Status, "open") {
		state = "open"
	}
	result := object{
		"number": p.Number, "title": p.Title, "body": p.Description, "user": author,
		"html_url": c.subjectURL(repo, "pulls", p.Number),
		"state":    state, "merged": merged, "draft": p.WorkInProgress,
		"created_at": p.SubmitDate, "updated_at": p.updated(), "closed_at": p.CloseDate, "merged_at": mergedAt,
		"comments": p.CommentCount, "labels": []object{},
		"head": object{"ref": p.SourceBranch, "sha": head, "repo": headRepo},
		"base": object{"ref": p.TargetBranch, "sha": base, "repo": forgejoRepo(repo)},
	}
	if detail {
		if mergeBase, err := git("merge-base", base, head); err == nil {
			result["merge_base"] = strings.TrimSpace(string(mergeBase))
		}
	}
	return result, nil
}

func (c *client) listPulls(repo string, id int64, q url.Values) ([]object, error) {
	offset, count, err := pagination(q)
	if err != nil {
		return nil, err
	}
	query := is("Target Project", repo)
	switch q.Get("state") {
	case "open", "":
		query += " and open"
	case "closed":
		query += " and (merged or discarded)"
	case "all":
	default:
		return nil, problem(400, "Unknown pull request state.")
	}
	if head := q.Get("head"); head != "" {
		query += " and " + is("Source Branch", head)
	}
	if author := q.Get("poster"); author != "" {
		query += " and submitted by " + quote(author)
	}
	if q.Get("labels") != "" {
		return nil, unsupported()
	}
	query += ` order by "Last Activity Date" desc, "Number" desc`
	var rows []pull
	if err := c.call("GET", "pulls", paged(query, offset, count), nil, &rows); err != nil {
		return nil, err
	}
	result := make([]object, 0, len(rows))
	for _, p := range rows {
		if p.TargetProjectID != id || p.ID <= 0 || p.Number <= 0 {
			return nil, problem(502, "OneDev returned a pull request outside the requested project.")
		}
		item, err := c.pullJSON(repo, p, false)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, nil
}

func numeric(raw string) (int64, error) {
	number, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || number < 1 {
		return 0, problem(400, "Expected a positive OneDev number.")
	}
	return number, nil
}

func (c *client) pulls(method, repo string, id int64, tail []string, q url.Values, body object) (any, error) {
	if len(tail) == 0 {
		switch method {
		case "GET":
			return c.listPulls(repo, id, q)
		case "POST":
			return c.createPull(repo, id, body)
		default:
			return nil, unsupported()
		}
	}
	diff := strings.HasSuffix(tail[0], ".diff")
	number, err := numeric(strings.TrimSuffix(tail[0], ".diff"))
	if err != nil {
		return nil, err
	}
	p, err := c.findPull(repo, id, number)
	if err != nil {
		return nil, err
	}
	if method == "GET" {
		switch strings.Join(tail[1:], "/") {
		case "":
			if diff {
				return c.gitDiff(p)
			}
			return c.pullJSON(repo, p, true)
		case "reviews":
			return c.reviews(p, q)
		case "commits":
			return c.gitCommits(p, q)
		}
	}
	if method == "PATCH" && len(tail) == 1 && !diff {
		state, _ := body["state"].(string)
		if len(body) == 1 && (state == "open" || state == "closed") {
			if strings.EqualFold(p.Status, "merged") {
				return nil, problem(409, "A merged OneDev pull request cannot change state.")
			}
			if (state == "open") == strings.EqualFold(p.Status, "open") {
				return nil, nil
			}
			action := "reopen"
			if state == "closed" {
				action = "discard"
			}
			return nil, c.call("POST", p.path()+"/"+action, nil, "", nil)
		}
	}
	return nil, unsupported()
}

func (c *client) createPull(repo string, id int64, body object) (object, error) {
	head, _ := body["head"].(string)
	base, _ := body["base"].(string)
	title, _ := body["title"].(string)
	draft, _ := body["draft"].(bool)
	upperTitle := strings.ToUpper(title)
	draft = draft || strings.HasPrefix(upperTitle, "WIP:") || strings.HasPrefix(upperTitle, "[WIP]")
	if owner, branch, ok := strings.Cut(head, ":"); ok {
		// Forgejo supplies only the owner's name; a fork cannot be selected unambiguously.
		if owner != strings.Split(repo, "/")[0] && (c.prefix == "" || owner != strings.Split(strings.TrimPrefix(repo, c.prefix+"/"), "/")[0]) {
			return nil, problem(501, "Open pull requests from forks in OneDev.")
		}
		head = branch
	}
	if head == "" || base == "" || strings.TrimSpace(title) == "" {
		return nil, problem(400, "Pull request creation requires head, base and title.")
	}
	var created int64
	err := c.call("POST", "pulls", nil, object{
		"targetProjectId": id, "sourceProjectId": id, "targetBranch": base, "sourceBranch": head,
		"title": title, "description": body["body"], "workInProgress": draft,
	}, &created)
	if err != nil {
		return nil, err
	}
	var p pull
	if err := c.call("GET", fmt.Sprintf("pulls/%d", created), nil, nil, &p); err != nil {
		return nil, problem(502, "OneDev accepted the pull request. Check OneDev before retrying.")
	}
	if p.ID != created || p.Number <= 0 || p.TargetProjectID != id {
		return nil, problem(502, "OneDev accepted the pull request but returned an unexpected result. Check OneDev before retrying.")
	}
	return c.pullJSON(repo, p, false)
}

func (c *client) reviews(p pull, q url.Values) ([]object, error) {
	offset, count, err := pagination(q)
	if err != nil {
		return nil, err
	}
	var rows []struct {
		UserID     int64
		Status     string
		StatusDate string
	}
	if err := c.call("GET", p.path()+"/reviews", nil, nil, &rows); err != nil {
		return nil, err
	}
	result := []object{}
	for i := offset; i < len(rows) && i < offset+count; i++ {
		row := rows[i]
		state := strings.ToUpper(row.Status)
		if state == "REQUESTED_FOR_CHANGES" {
			state = "REQUEST_CHANGES"
		}
		actor, err := c.actor(row.UserID)
		if err != nil {
			return nil, err
		}
		result = append(result, object{
			"id": row.UserID, "user": actor, "state": state, "submitted_at": row.StatusDate,
			"body": "", "comments_count": 0,
		})
	}
	return result, nil
}

func (c *client) contents(id int64, path, revision string) (object, error) {
	var file struct {
		Base64Content string
		Size          int64
		IsPartial     bool
	}
	if revision == "" {
		return nil, problem(400, "A file revision is required.")
	}
	err := c.call("GET", fmt.Sprintf("repositories/%d/files", id), url.Values{"revision": {revision}, "file": {path}}, nil, &file)
	if file.IsPartial {
		return nil, problem(413, "OneDev returned only part of the file.")
	}
	return object{"encoding": "base64", "content": file.Base64Content, "size": file.Size}, err
}

func (c *client) commit(id int64, sha string) (object, error) {
	var row struct {
		Hash         string
		Subject      string
		Body         string
		CommitDate   string
		ParentHashes []string
	}
	q := url.Values{"field": {"SUBJECT", "BODY", "COMMIT_DATE", "PARENTS"}}
	if err := c.call("GET", fmt.Sprintf("repositories/%d/commits/%s", id, sha), q, nil, &row); err != nil {
		return nil, err
	}
	if !strings.EqualFold(row.Hash, sha) {
		return nil, problem(502, "OneDev did not return the requested commit.")
	}
	message := row.Subject
	if row.Body != "" {
		message += "\n\n" + row.Body
	}
	return forgejoCommit(row.Hash, row.CommitDate, message, row.ParentHashes), nil
}
