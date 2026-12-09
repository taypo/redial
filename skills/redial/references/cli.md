# redial CLI reference

Commands print results on stdout and errors on stderr, prefixed `redial:`.
Exit status is 0 on success and 1 on an error; `redial agent install` exits
2 when it skipped a file the user changed, and `redial import` when it
skipped a host.

## Contents

- list
- add
- rm
- import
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

## import

```
redial import ssh-config|known-hosts [FILE] [--apply] [--into FOLDER]
       [--host PATTERN]... [--json] [--rename] [--include-duplicates]
       [--allow-commands] [--no-ssh-config]
```

Without `--apply` it only prints the plan and does not sync. FILE defaults to
`~/.ssh/config` or `~/.ssh/known_hosts`; `--into` to `imported` (`--into ""`
is the top level). `--host` takes ssh-style patterns (`*`, `?`, `!`),
matched without case; repeat it for several. Each host's settings are what
ssh resolves for the name (first value wins; `IdentityFile`, forwards and
`SendEnv` add up; Host patterns match case and all, as in ssh); from
`~/.ssh/config`, a value that `Host *` decides is left to ssh unless the
target folder sets the same thing. known_hosts names are resolved against
`~/.ssh/config` unless `--no-ssh-config`; a port in the entry wins.

`--json` prints `{source, into, applied, items, notes, summary}`. Each item
has `name` (in the source), `path` (in redial), `action`, `reason`,
`existing` (the redial host it collides with), `user` (the user it connects
as, own or from the folder; empty means the local login), `from`, `options`
(`[{key, value, from}]`), `warnings` and `commands`. Actions:

| Action | Meaning |
|---|---|
| `add` | Imported (or would be) |
| `present` | Already in redial with the same settings |
| `name-taken` | The name holds another host; `--rename` gives `name-2` |
| `duplicate` | A redial host reaches the same HostName, port and user; `--include-duplicates` imports it anyway |
| `commands` | From another file and runs a program or loads a library (`ProxyCommand`, `PKCS11Provider`, a `ProxyJump` that is not plain hops...); needs `--allow-commands` |
| `invalid` | A name or setting redial cannot hold, a block the local ssh refuses, or a host `ssh -G` shows would connect differently (the reason names the settings) |

Hosts of the sessions file, when `~/.ssh/config` includes it, are not offered again. Existing hosts are never changed. Exit status 2 when an item is neither
`add` nor `present`, or when lines of the file were skipped (hashed
known_hosts names...).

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
