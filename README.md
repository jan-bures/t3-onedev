<img src="assets/icon.svg" width="64" height="64" alt="">

# t3-onedev

Use OneDev from stock T3 Code through its **Forgejo / Gitea** provider.
`t3-onedev` is a small executable named `tea` that translates T3's CLI
requests into OneDev REST calls. Existing clones, remotes, and Git credentials
work directly with OneDev.

## Set up on Windows

Build with Go 1.21 or later. Fully exit T3 Code and run these commands in
PowerShell from this repository.

```powershell
go build -o bin/tea.exe .
$env:Path = "$(Join-Path $PWD bin);$env:Path"
$env:T3_ONEDEV_URL = 'https://git.example.com'
$env:T3_ONEDEV_TOKEN_FILE = 'C:\path\outside\the\workspace\onedev-token.txt'
tea --version
tea login status --output json
```

Put a OneDev access token in the specified file and keep it outside source
control. Give the token access to the projects and operations you use. The login
check should show `t3-onedev`, your OneDev account name, and `"valid":"true"`.

Launch T3 Code from that PowerShell session so its server inherits the variables.
Enable **Forgejo / Gitea** in **Settings → Source control & issues**, then open a
local clone with its existing OneDev remote. For WSL or a remote T3 environment,
build `tea` and configure its environment on the machine running the T3 server.
If you already use Gitea's `tea`, set `T3_ONEDEV_REAL_TEA` to its absolute path
before putting the adapter first on `PATH`.

The default repository shape is `owner/repo`. For a OneDev project such as
`studio/games/rocket`, set `T3_ONEDEV_PROJECT_PREFIX=studio` and keep the
remote at its full path. Use an HTTPS remote for this setup because T3 uses its
path to select the matching provider login. For a standard two-segment project
with an SSH alias, set `T3_ONEDEV_SSH_HOST` to the alias in the Git remote.
For custom issue workflows, set `T3_ONEDEV_CLOSED_STATES` to a comma-separated
list of states T3 should show as closed. It defaults to `Closed`.
Issue creation sends OneDev's standard required fields as `Type=Task` and
`Priority=Normal`. For a custom schema, set `T3_ONEDEV_ISSUE_FIELDS` to a JSON
object with the exact field names and values to send. Use `{}` for a schema
that needs no field values.

## Supported workflows

| T3 operation | OneDev behavior |
| --- | --- |
| Authenticate and inspect repositories | Check the token, look up the project, retrieve clone URLs and the default branch |
| Pull requests | List, view, open within the same project, close, reopen, and check out through Git |
| Pull request code | Read commits and a three-dot diff from the Git checkout, using the captured OneDev commits |
| Checks | Read OneDev build statuses for the PR head SHA |
| Issues | List, search, view, and create basic issues within a project |

The adapter returns native OneDev links. T3's Forgejo URL parser expects
`/pulls/` and `/issues/`, so opening those links in a browser works and
T3's paste-to-link and URL-driven watch flows have limited support.

Use OneDev for merging, managing required checks, commenting, inline reviews,
labels, assignees, and creating repositories or cross-project PRs. OneDev can
assign the same number to an issue and a pull request. Forgejo uses one
conversation URL for both, so the adapter reports a conflict when it sees an
overlap. OneDev builds on a generated merge commit are outside the head-SHA
check. OneDev may hide author information from non-admin access tokens.

## Compatibility

The adapter implements the `tea --version`, JSON login discovery,
`tea api --include`, and `tea pulls checkout` calls from T3 Code Beta 0.1.11.
For a T3 upgrade, confirm discovery and run `go test ./...`. The CLI contract
and endpoint definitions are available in the upstream sources.
[T3 Forgejo provider](https://github.com/pingdotgg/t3code/tree/194025ef11027c95b0d226a4d2bbdafb92279eab/packages/source-control-forgejo)
· [OneDev REST resources](https://github.com/theonedev/onedev/tree/852a011a10c0177b0dad690edea7c0285a9c7de2/server-core/src/main/java/io/onedev/server/rest/resource)
· [OneDev access tokens](https://docs.onedev.io/tutorials/security/manage-access-tokens)
