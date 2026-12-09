# redial

[![CI](https://github.com/taypo/redial/actions/workflows/ci.yml/badge.svg)](https://github.com/taypo/redial/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/taypo/redial)](https://github.com/taypo/redial/releases)
[![License](https://img.shields.io/github/license/taypo/redial)](LICENSE)

redial is a terminal SSH connection manager. Keep your hosts in folders, find
one in a few keystrokes, press Enter, and you are in. Hosts are stored in a
plain ssh_config file that ssh itself can read.

![redial](docs/images/tree.png)

- **Folders**, nested as deep as you like, with folder defaults (`User`,
  `ProxyJump`, `IdentityFile`...) that every host below inherits.
- **Fuzzy search** over names, folders, users and addresses.
- **Remembers where you were**: the cursor stays on the last host you
  connected to, even when the session drops.
- **Your `~/.ssh/config` hosts** show up too, read-only.
- **Copy** `user@host` or a plain ssh command that works without redial.
- **Copy your public key** to a host, and **browse its files** with
  Midnight Commander (or sftp).
- **Sync** your hosts between machines through a private git repository.
- **A CLI** for scripts and coding agents: `list --json`, `add`, `rm`, shell
  completion, `redial <query>` to connect directly.
- One static binary for Linux, macOS and FreeBSD.

## Install

**Homebrew** (macOS):

```sh
brew tap taypo/redial https://github.com/taypo/redial
brew install --cask taypo/redial/redial
```

**Script** (Linux, macOS, FreeBSD), installs to `~/.local/bin`:

```sh
curl -fsSL https://raw.githubusercontent.com/taypo/redial/master/install.sh | sh
```

**pip** (Linux, macOS): the package holds the same binary, with no Python
code:

```sh
pipx install redial      # or: uv tool install redial, pip install redial
```

**Packages**: `.deb`, `.rpm` and `.apk` files are on the
[releases page](https://github.com/taypo/redial/releases):

```sh
sudo apt install ./redial_*_amd64.deb     # Debian, Ubuntu
sudo dnf install ./redial-*.x86_64.rpm    # Fedora, RHEL
sudo apk add --allow-untrusted ./redial_*_x86_64.apk   # Alpine
```

**Go**:

```sh
go install github.com/taypo/redial/cmd/redial@latest
```

[Midnight Commander](https://midnight-commander.org/) (`mc`) is optional; the
browse key uses it when it is installed and the host needs nothing beyond
user, address and port. Otherwise (no `mc`, or a host with `ProxyJump`,
`IdentityFile` and the like, which `mc` cannot pass on) it opens `sftp` with
the host's options.

### Coming from redial 0.x (pip)

Your hosts need nothing: redial 1.0 reads the same
`~/.config/redial/sessions` file and moves its state file by itself.

To stay with pip, upgrade as usual: `pip install -U redial` or
`pipx upgrade redial` replaces 0.x with 1.0. To switch to another way of
installing, the install script removes the old pip package (set
`REDIAL_KEEP_PIP=1` to keep it), and if an old `redial` is still on your
`PATH`, the app offers to remove it the first time it starts.

## Use

Run `redial`. The keys are shown at the bottom; `?` lists them all.

| Key | Action |
|---|---|
| `Enter` | Connect, or open/close a folder |
| `/` | Search |
| `a` `F7` | Add a host |
| `D` | Duplicate a host (same settings, next number: `api-1` → `api-2`) |
| `i` | Import hosts from `~/.ssh/config` or `~/.ssh/known_hosts` |
| `e` `F9` | Edit a host, or a folder's defaults |
| `E` | Edit the host's block in `$EDITOR` |
| `r` | Rename |
| `n` `F6` | New folder |
| `d` `F8` | Remove |
| `K` `J` | Move up / down (also Ctrl/Alt + arrows) |
| `y` | Copy `user@host` |
| `Y` | Copy an ssh command that works without redial |
| `c` `F3` | Copy a public key to the host |
| `b` `F5` | Browse files (mc or sftp) |
| `s` | Sync now |
| `q` | Quit |

Adding a host asks for the basics; the rest (IdentityFile, ProxyJump,
ForwardAgent, port forwards, RemoteCommand, X11) is under **Advanced**, and any
other ssh option can go in the free-form box.

![Add host](docs/images/add.png)

![Search](docs/images/search.png)

### From the shell

```sh
redial web            # connect when one host matches "web", else open the search
redial list           # hosts with user@host[:port]
redial list --json    # everything, including a plain ssh command per host
redial add work/web-3 --hostname 10.0.0.3 --user deploy -o ProxyJump=bastion
redial rm work/web-3
redial rm -r work/old # a folder and all its hosts
```

### Import hosts

```sh
redial import ssh-config                   # preview what ~/.ssh/config gives
redial import ssh-config --apply           # add them under imported/
redial import known-hosts --into lab --apply
redial import ssh-config team.conf --host 'web*' --apply
```

An import shows what it would do and writes nothing until `--apply`. Each
name gets the settings ssh would use for it, including those of wildcard
blocks such as `Host *.corp`, so it connects the same way from its new
folder; what `Host *` decides stays in `~/.ssh/config`, which ssh still
reads, unless the target folder sets the same thing. A
known_hosts name is resolved against `~/.ssh/config` the same way
(`--no-ssh-config` takes addresses only); hashed names and patterns are
skipped and counted. A host is skipped, never overwritten, when its name is
taken (`--rename` picks `name-2`) or a redial host already reaches its
address (`--include-duplicates`). Hosts from another file that run a program
or load a library (`ProxyCommand`, `LocalCommand`, `PKCS11Provider`...) need
`--allow-commands`. Each host is checked with `ssh -G` before and after:
one that would connect differently is skipped, naming the settings that
change. Running the same import again adds nothing. `--json`
prints the plan; the exit status is 2 when a host or a line of the file was
skipped for a reason other than being there already.
`i` in the TUI does the same with a list to tick.

Tab completion of host names:

```sh
source <(redial completion zsh)          # in ~/.zshrc, after compinit
source <(redial completion bash)         # in ~/.bashrc
redial completion fish | source          # in ~/.config/fish/config.fish
```

## Hosts file

Hosts live in `~/.config/redial/sessions` (`$XDG_CONFIG_HOME` is honoured), in
ssh_config format. A folder is part of the host name, and a `Host folder/*`
block holds defaults for everything in that folder:

```
Host acme/prod/*
    User deploy
    ProxyJump bastion.acme.example.com

Host acme/prod/api-1
    HostName 203.0.113.11
```

redial keeps the file as you wrote it: a change touches only the block it
is about, so comments, order and indentation elsewhere survive and editing
by hand is fine. When a host sets an option itself, that wins; otherwise the
nearest folder's default applies. Options that ssh adds up instead of taking
the first value (`IdentityFile`, `CertificateFile`, `LocalForward`,
`RemoteForward`, `DynamicForward`, `SendEnv`) collect from the host and every
folder above it. Options above the first `Host` line and
`Match` blocks are kept but not applied.

redial connects with your system `ssh`, passing the host's options with `-o`,
so your `~/.ssh/config`, keys and agent all work as usual. To use the hosts
with plain ssh as well, add `Include ~/.config/redial/sessions` at the top of
`~/.ssh/config`; ssh then takes the first value it finds in file order,
rather than the nearest folder's.

## Sync between machines

Keep the hosts file in a **private** git repository:

```sh
redial sync init git@github.com:you/redial-hosts.git
```

If the repository is empty, your file is pushed to it; if it already has
hosts, they are used and your previous file is kept as a backup. From then on
redial pulls when it starts and commits and pushes after every change, in the
background. `s` in the app, or `redial sync`, syncs right away. When two
machines change the same lines, redial keeps your file and tells you where to
resolve it. It uses your system `git`, so your ssh keys and credential helpers
apply.

## Coding agents

redial ships a skill that teaches coding agents (Claude Code, Codex, Cursor,
GitHub Copilot, Gemini CLI) to look up, add and remove hosts with the CLI,
without ever starting an interactive session:

```sh
redial agent install
```

It goes to `~/.agents/skills/redial`, and to `~/.claude/skills/redial` when
you use Claude Code. Running it again after an upgrade updates it; files you
edited are left alone. `redial agent status` and `redial agent uninstall` do
what they say. The skill is also in [`skills/redial`](skills/redial) for
`gh skill install taypo/redial redial` or `npx skills add taypo/redial`.

## Configuration

`~/.config/redial/config.toml` is optional:

```toml
# What b / F5 runs. Placeholders: {name} {host} {user} {user@} {port} {:port}
browse_command = "mc . sh://{user@}{host}{:port}"

# Set by redial sync init.
sync = "git@github.com:you/redial-hosts.git"
```

State (the selected host, collapsed folders) is kept in
`~/.local/state/redial/state.json`.

## Docker

There is no published image; the [Dockerfile](Dockerfile) builds one from
the source:

```sh
docker build -t redial .
docker run -it --rm -v ~/.config/redial:/root/.config/redial -v ~/.ssh:/root/.ssh:ro redial
```

After `redial sync init`, the sessions file is a link into the sync clone.
Mount the clone at the same path and point redial at it:

```sh
docker run -it --rm -v ~/.config/redial:/root/.config/redial -v ~/.ssh:/root/.ssh:ro \
  -v "$HOME/.local/share/redial:$HOME/.local/share/redial" -e XDG_DATA_HOME="$HOME/.local/share" redial
```

Run `redial sync` on the host itself: git in the container refuses a clone
owned by another user.

## Platforms

Linux, macOS 13 or later, and FreeBSD, on amd64 and arm64. Windows is not
supported. redial runs your system `ssh`, which has to be installed.

## Development

```sh
go build ./cmd/redial
go test -race ./...
golangci-lint run ./...
```

Releases are cut by release-please and built by GoReleaser in GitHub Actions.

## License

redial is licensed under the [GNU General Public License v3.0](LICENSE).
