package main

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

var commitPattern = regexp.MustCompile("^[0-9a-fA-F]{40}([0-9a-fA-F]{24})?$")

func git(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=never")
	return cmd.Output()
}

func safeGitURL(raw string) bool {
	target, err := url.Parse(raw)
	if err == nil && target.Hostname() != "" && target.Fragment == "" && target.RawQuery == "" {
		switch target.Scheme {
		case "https":
			return target.User == nil
		case "http":
			return target.User == nil && loopback(target.Hostname())
		case "ssh":
			if target.User == nil {
				return true
			}
			_, password := target.User.Password()
			return !password
		}
	}
	return false
}

func (c *client) fetch(p pull, refs ...string) error {
	httpURL, sshURL, err := c.cloneURLs(p.TargetProjectID)
	if err != nil {
		return err
	}
	remote := httpURL
	if origin, err := git("remote", "get-url", "origin"); err == nil && strings.HasPrefix(strings.TrimSpace(string(origin)), "ssh://") {
		remote = sshURL
	}
	if !safeGitURL(remote) {
		return problem(502, "OneDev did not return a supported Git clone URL.")
	}
	args := []string{"-c", "protocol.allow=never", "-c", "protocol.https.allow=always",
		"-c", "protocol.http.allow=always", "-c", "protocol.ssh.allow=always",
		"fetch", "--no-tags", "--no-write-fetch-head", "--", remote}
	if _, err := git(append(args, refs...)...); err != nil {
		return problem(502, "Git could not fetch the OneDev pull request refs. Check the checkout and its Git credentials.")
	}
	return nil
}

func hasCommit(sha string) bool {
	_, err := git("cat-file", "-e", sha+"^{commit}")
	return err == nil
}

func pullRef(number int64) string { return fmt.Sprintf("refs/pulls/%d/head", number) }

func (c *client) checkout(repo, reference string) error {
	if !validPath(repo) || strings.Count(repo, "/") != 1 {
		return problem(400, "Expected a Forgejo owner/repository.")
	}
	number, err := numeric(reference)
	if err != nil {
		return err
	}
	repo = c.projectPath(repo)
	id, err := c.projectID(repo)
	if err != nil {
		return err
	}
	p, err := c.findPull(repo, id, number)
	if err != nil {
		return err
	}
	update, err := c.latest(p)
	if err != nil {
		return err
	}
	if !hasCommit(update.HeadCommitHash) {
		if err := c.fetch(p, pullRef(number)); err != nil {
			return err
		}
	}
	if !hasCommit(update.HeadCommitHash) {
		return problem(409, "The OneDev pull request head moved. Reload the pull request and retry.")
	}
	branch := fmt.Sprintf("pulls/%d", number)
	if _, err := git("show-ref", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
		_, err = git("switch", branch)
		if err != nil {
			return problem(409, "Git could not switch to the existing pull request branch.")
		}
		return nil
	}
	if _, err := git("switch", "--create", branch, update.HeadCommitHash); err != nil {
		return problem(409, "Git could not create the pull request branch. Check for local changes or another worktree using it.")
	}
	return nil
}

func (c *client) comparison(p pull) (base, head string, err error) {
	update, err := c.latest(p)
	if err != nil {
		return "", "", err
	}
	base, head = update.TargetHeadCommitHash, update.HeadCommitHash
	var refs []string
	if !hasCommit(head) {
		refs = append(refs, pullRef(p.Number))
	}
	if !hasCommit(base) {
		branch := "refs/heads/" + p.TargetBranch
		if _, err := git("check-ref-format", branch); err != nil {
			return "", "", problem(502, "OneDev returned an invalid target branch.")
		}
		refs = append(refs, branch)
	}
	if len(refs) > 0 {
		if err := c.fetch(p, refs...); err != nil {
			return "", "", err
		}
	}
	return base, head, nil
}

func (c *client) gitDiff(p pull) ([]byte, error) {
	base, head, err := c.comparison(p)
	if err != nil {
		return nil, err
	}
	raw, err := git("-c", "core.quotePath=false", "diff", "--no-ext-diff", "--no-textconv", "--no-color", "--src-prefix=a/", "--dst-prefix=b/", base+"..."+head, "--")
	if err != nil {
		return nil, problem(502, "Git could not compare the captured OneDev commits.")
	}
	return raw, nil
}

func commitDiff(sha string) ([]byte, error) {
	raw, err := git("-c", "core.quotePath=false", "show", "--format=", "--first-parent", "--diff-merges=first-parent",
		"--no-ext-diff", "--no-textconv", "--no-color", "--src-prefix=a/", "--dst-prefix=b/", sha, "--")
	if err != nil {
		return nil, problem(502, "Git could not show the selected commit. Fetch the pull request first.")
	}
	return raw, nil
}

func forgejoCommit(sha, date, message string, parentHashes []string) object {
	parents := make([]object, 0, len(parentHashes))
	for _, parent := range parentHashes {
		parents = append(parents, object{"sha": parent})
	}
	return object{
		"sha": sha, "author": nil, "parents": parents,
		"commit": object{"message": strings.TrimSpace(message), "committer": object{"date": date}},
	}
}

func (c *client) gitCommits(p pull, q url.Values) ([]object, error) {
	offset, limit, err := pagination(q)
	if err != nil {
		return nil, err
	}
	base, head, err := c.comparison(p)
	if err != nil {
		return nil, err
	}
	raw, err := git("log", "-z", "--format=%H%x1f%P%x1f%cI%x1f%B", fmt.Sprintf("--skip=%d", offset), fmt.Sprintf("--max-count=%d", limit), base+".."+head, "--")
	if err != nil {
		return nil, problem(502, "Git could not list the captured OneDev commits.")
	}
	result := []object{}
	for _, row := range strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00") {
		if row == "" {
			continue
		}
		fields := strings.SplitN(row, "\x1f", 4)
		if len(fields) != 4 {
			return nil, problem(502, "Git returned an unexpected commit record.")
		}
		result = append(result, forgejoCommit(fields[0], fields[2], fields[3], strings.Fields(fields[1])))
	}
	return result, nil
}

func (c *client) statuses(repo, sha string, q url.Values) ([]object, error) {
	if !commitPattern.MatchString(sha) {
		return nil, problem(400, "Expected a full commit hash.")
	}
	offset, count, err := pagination(q)
	if err != nil {
		return nil, err
	}
	query := is("Commit", repo+":"+sha) + " order by " + quote("Number") + " desc"
	var rows []struct {
		ID         int64
		Number     int64
		JobName    string
		Status     string
		SubmitDate string
		FinishDate string
	}
	if err := c.call("GET", "builds", paged(query, offset, count), nil, &rows); err != nil {
		return nil, err
	}
	result := make([]object, 0, len(rows))
	for _, build := range rows {
		state := "pending"
		switch strings.ToUpper(build.Status) {
		case "SUCCESSFUL":
			state = "success"
		case "FAILED", "TIMED_OUT", "CANCELLED":
			state = "failure"
		case "WAITING", "PENDING", "RUNNING":
		default:
			state = "error"
		}
		date := build.FinishDate
		if date == "" {
			date = build.SubmitDate
		}
		result = append(result, object{
			"id": build.ID, "context": build.JobName, "status": state, "description": build.Status,
			"target_url": c.subjectURL(repo, "builds", build.Number), "updated_at": date,
		})
	}
	return result, nil
}
