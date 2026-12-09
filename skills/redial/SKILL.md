---
name: redial
description: >-
  Manages saved SSH hosts with the redial CLI: lists, adds and removes hosts
  and folders kept in ~/.config/redial/sessions (ssh_config format), reads a
  host's address, user, port and options, gives the ssh command for a host and
  syncs the hosts through git. Use when the user wants to save, find, organize
  or remove SSH servers or connections, asks how to reach a server or what
  settings it uses, or mentions redial, even without naming it.
license: GPL-3.0-or-later
metadata:
  redial-version: "{{VERSION}}"
---

# redial

redial is a terminal SSH connection manager. Hosts live in
`~/.config/redial/sessions` (`$XDG_CONFIG_HOME/redial/sessions` when that
variable is set to an absolute path; the same goes for `config.toml` below),
an ssh_config file where a folder is part of the
name: `Host work/azure/web-1` is host `web-1` in folder `work/azure`. Hosts in
`~/.ssh/config` are shown too, read-only.

## Before anything

Run `command -v redial && redial version`. If redial is missing, read
`references/install.md` and ask the user which way to install it before
installing anything.

## Rules

- **Never run bare `redial` or `redial <query>`.** They open the TUI or an
  interactive ssh session and hang a non-interactive shell. To connect, give
  the user the command (see "Connect") and let them run it.
- Read hosts with `redial list --json`; never parse the TUI or guess.
- Change hosts with `redial add` and `redial rm`. Edit the sessions file by
  hand only for what the CLI cannot do (folder defaults, renames, edits), one
  block at a time, keeping every other line as it is.
- Before any `redial rm`, show what goes (for a folder, every host under it)
  and get the user's explicit yes. Never remove more than they named.
- Never overwrite, recreate or reformat the sessions file or
  `~/.config/redial/config.toml`.
- Hosts with `"source": "ssh_config"` belong to `~/.ssh/config`; redial does
  not change them.

## Read hosts

```sh
redial list --json     # [{name, hostname, user, port, source, options, command}]
redial list --names    # one name per line
```

`hostname`, `user`, `port` and `options` include what the host inherits from
its folder defaults. `command` is a plain ssh command that reaches the host
without redial.

## Add a host

```sh
redial list --names | grep -qx 'work/web-3' || \
  redial add work/web-3 --hostname 10.0.0.3 --user deploy --port 2222 \
    -o ProxyJump=bastion -o IdentityFile=~/.ssh/work_ed25519
```

`add` fails when the name exists, so check first. The folder is the name's
path; folders need no separate creation. Any ssh option goes in with
`-o Key=Value`, repeatable.

## Import hosts

```sh
redial import ssh-config --json            # plan only: writes nothing
redial import ssh-config --apply           # into imported/
redial import known-hosts --into lab --host 'web*' --apply
```

Show the user the plan (without `--apply`) and import only after they agree.
Exit status 2 means some hosts were skipped (`action` other than `add` or
`present` in the JSON); never retry with `--allow-commands`,
`--include-duplicates` or `--rename` unless the user asks.

## Change or rename a host

There is no edit command. Either remove and add again (after the user agrees),
or edit that one `Host` block in the sessions file. See
`references/sessions-format.md`.

## Remove

```sh
redial rm work/web-3        # a host
redial rm -r work/old       # a folder and every host in it
```

## Connect

Give the user `redial work/web-3` to run in their terminal, or the `command`
field from `list --json` when they want plain ssh.

## Folder defaults

A `Host work/*` block sets options for every host under `work/` that does not
set them itself; the nearest folder wins. Add or edit these blocks by hand;
see `references/sessions-format.md`.

## Sync

When `~/.config/redial/config.toml` has a `sync` line, the sessions file is a
link into a git clone and redial commits and pushes after each change.

- `redial sync` pulls and pushes now.
- `redial sync init <git-url>` sets sync up; run it only with a private
  repository URL the user gave you.
- On a conflict redial keeps the local file and names the clone; tell the
  user rather than resolving it yourself.

## Verify

After a change, run `redial list --json` again and check that the host is
there with the expected values, or gone.

## Gotchas

- Names: no spaces or any of `" * ? ! @ , # = \`, no leading `-`, no empty
  path segments.
- "the sessions file changed on disk": another redial or a sync wrote it;
  run the command again.
- A `Host` line with several names, or a name used twice, is kept but not
  listed.
- `Match` blocks, and options above the first `Host` line, are kept but not
  applied.
- Linux, macOS and FreeBSD only.

## References

- `references/cli.md`: every command, flag and output field.
- `references/sessions-format.md`: the file format, folders, folder defaults.
- `references/install.md`: install and upgrade.
