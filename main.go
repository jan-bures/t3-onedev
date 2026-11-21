package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const adapterLogin = "t3-onedev"

type object = map[string]any

type apiError struct {
	status int
	detail string
}

func (e *apiError) Error() string { return e.detail }

func problem(status int, detail string) error { return &apiError{status, detail} }

func statusOf(err error) int {
	var typed *apiError
	if errors.As(err, &typed) {
		return typed.status
	}
	return 502
}

func main() { os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }

func run(args []string, in io.Reader, out, diagnostics io.Writer) int {
	if len(args) == 1 && args[0] == "--version" {
		fmt.Fprintln(out, "tea 0.16.0 (t3-onedev adapter)")
		return 0
	}
	client, err := loadClient()
	if err != nil {
		fmt.Fprintln(diagnostics, err)
		return 1
	}
	if len(args) == 4 && args[0] == "login" &&
		(args[1] == "status" || args[1] == "list") && args[2] == "--output" && args[3] == "json" {
		logins := []object{}
		if client != nil {
			user, err := client.me()
			if err != nil {
				fmt.Fprintln(diagnostics, err)
				return 1
			}
			logins = append(logins, object{
				"name": adapterLogin, "url": client.loginURL(), "user": user.Name,
				"valid": "true", "default": "true", "ssh_host": client.sshHost,
			})
		}
		if real := os.Getenv("T3_ONEDEV_REAL_TEA"); real != "" {
			cmd, err := realTea(real, args)
			if err != nil {
				fmt.Fprintln(diagnostics, err)
				return 1
			}
			raw, err := cmd.Output()
			var others []object
			if err != nil || json.Unmarshal(raw, &others) != nil {
				fmt.Fprintln(diagnostics, "Could not read logins from the configured tea executable.")
				return 1
			}
			for _, login := range others {
				if login["name"] == adapterLogin {
					continue
				}
				delete(login, "token")
				delete(login, "password")
				if client != nil {
					login["default"] = "false"
				}
				logins = append(logins, login)
			}
		}
		_ = json.NewEncoder(out).Encode(logins)
		return 0
	}
	if len(args) == 0 || flag(args, "--login") != adapterLogin {
		if real := os.Getenv("T3_ONEDEV_REAL_TEA"); real != "" {
			cmd, err := realTea(real, args)
			if err == nil {
				cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, diagnostics
				err = cmd.Run()
			}
			if err == nil {
				return 0
			}
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				return exit.ExitCode()
			}
			fmt.Fprintln(diagnostics, "Could not run the configured tea executable.")
			return 1
		}
		fmt.Fprintln(diagnostics, "The OneDev adapter requires the t3-onedev login.")
		return 1
	}
	if client == nil {
		fmt.Fprintln(diagnostics, "Set T3_ONEDEV_URL and T3_ONEDEV_TOKEN_FILE to configure the OneDev login.")
		return 1
	}
	switch args[0] {
	case "api":
		status, value, err := client.serve(args[1:], in)
		if err != nil {
			status, value = statusOf(err), object{"message": err.Error()}
		}
		fmt.Fprintf(diagnostics, "HTTP/1.1 %d %s\n", status, http.StatusText(status))
		if raw, ok := value.([]byte); ok {
			_, _ = out.Write(raw)
		} else if value != nil {
			_ = json.NewEncoder(out).Encode(value)
		}
		// tea --include reports API failures in its HTTP status line.
		return 0
	case "pulls":
		if len(args) > 1 && args[1] == "checkout" {
			if err := client.checkout(flag(args, "--repo"), flag(args, "--branch")); err != nil {
				fmt.Fprintln(diagnostics, err)
				return 1
			}
			return 0
		}
	}
	fmt.Fprintln(diagnostics, "This tea command is outside the OneDev adapter contract.")
	return 1
}

func flag(args []string, name string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == name {
			return args[i+1]
		}
	}
	return ""
}

func realTea(path string, args []string) (*exec.Cmd, error) {
	self, err := os.Executable()
	if err != nil || !filepath.IsAbs(path) || strings.EqualFold(filepath.Clean(path), self) {
		return nil, errors.New("T3_ONEDEV_REAL_TEA must be the absolute path to a separate tea binary.")
	}
	selfInfo, selfErr := os.Stat(self)
	otherInfo, otherErr := os.Stat(path)
	if selfErr != nil || otherErr != nil || os.SameFile(selfInfo, otherInfo) {
		return nil, errors.New("T3_ONEDEV_REAL_TEA must be the absolute path to a separate tea binary.")
	}
	return exec.Command(path, args...), nil
}

func (c *client) serve(args []string, in io.Reader) (int, any, error) {
	if len(args) == 0 || args[0] != "--include" {
		return 0, nil, problem(400, "Expected tea api --include.")
	}
	target, err := url.Parse(args[len(args)-1])
	base, _ := url.Parse(c.loginURL())
	apiPath := strings.TrimSuffix(base.Path, "/") + "/api/v1/"
	if err != nil || target.User != nil || target.Fragment != "" ||
		target.Scheme != base.Scheme || !strings.EqualFold(target.Host, base.Host) ||
		!strings.HasPrefix(target.Path, apiPath) {
		return 0, nil, problem(400, "The API request does not match the configured OneDev login.")
	}
	method := flag(args, "--method")
	var body object
	if flag(args, "--data") == "@-" {
		raw, err := io.ReadAll(io.LimitReader(in, maxBody+1))
		if err != nil || len(raw) > maxBody || json.Unmarshal(raw, &body) != nil || body == nil {
			return 0, nil, problem(400, "Expected a JSON object on stdin.")
		}
	}
	value, err := c.route(method, strings.TrimPrefix(target.Path, apiPath), target.Query(), body)
	if err != nil {
		return 0, nil, err
	}
	if value == nil {
		return http.StatusNoContent, nil, nil
	}
	return http.StatusOK, value, nil
}
