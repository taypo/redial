# redial CLI reference

Commands print results on stdout and errors on stderr, prefixed `redial:`.
Exit status is 0 on success and 1 on an error; `redial agent install` exits
2 when it skipped a file the user changed.

## Contents

- list
- add
- rm
- sync
- agent
- other commands

## list

```
redial list            # name and user@host[:port], aligned
redial list --names    # names only
redial list --json     # JSON array
```

JSON fields:

| Field | Meaning |
|---|---|
| `name` | Full path, e.g. `work/azure/web-1`; for `~/.ssh/config` hosts, the alias |
| `hostname`, `user`, `port` | For sessions hosts, effective values with folder defaults; for `ssh_config` hosts, only what their own `Host` block says. Omitted when unset. Values are as written in the file: quotes and a trailing `# comment` are kept |
| `source` | `sessions` (editable) or `ssh_config` (read-only) |
| `options` | Other ssh options, first value of each (names compare without case, as in ssh), keyed by name as first written |
| `command` | A plain ssh command that reaches the host without redial (for `ssh_config` hosts, `ssh -- <alias>`) |

## add

```
redial add <name> --hostname H [--user U] [--port P] [-o Key=Value]...
```

Short forms: `-H`, `-u`, `-p`, `--option`. `--flag=value` works too. Fails
when the name exists or breaks the name rules, when a value spans lines,
when the port is not 1 to 65535 (`Port="22"` is fine), or for `-o Host=`, `Match=` or `Include=`.
Prints `Added <name>`.

## rm

```
redial rm <name>        # a host
redial rm -r <folder>   # a folder with all its hosts and folder defaults
redial rm -- -odd-name  # a name that starts with -
```

A plain `rm` means the host when a host and a folder share the name; `-r`
always means a folder and fails for a host. Fails for a folder with hosts unless `-r` is given. Prints
`Removed <name>`.

## sync

```
redial sync              # commit local changes, pull --rebase, push
redial sync init <url>   # clone url, link the sessions file into it
```

`init` pushes the local file when the repository has none; when both exist
and differ, the remote wins and the local file is kept as
`sessions.local-<date>-<time>`. `add` and `rm` sync on their own when sync is
set up. Uses the system git with the user's credentials.

## agent

```
redial agent install [--agent universal|claude-code]... [--dry-run] [--force]
redial agent uninstall            # no flags; removes only unchanged files redial wrote
redial agent status [--agent NAME]... [--json]
```

Installs this skill into `~/.agents/skills/redial` and, when `~/.claude`
exists, `~/.claude/skills/redial`. Files the user edited are skipped unless
`--force`; exit status 2 means something was skipped.

## Other commands

- `redial` and `redial <query>`: interactive; agents must not run them.
- `redial completion bash|zsh|fish`: prints a shell completion script.
- `redial version`, `redial help`.
