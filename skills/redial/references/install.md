# Installing redial

Ask the user which way they prefer before installing. Check with
`command -v redial && redial version`.

| Way | Command | Upgrade |
|---|---|---|
| Homebrew (macOS) | `brew tap taypo/redial https://github.com/taypo/redial && brew install --cask taypo/redial/redial` | `brew upgrade --cask redial` |
| Script (Linux, macOS, FreeBSD) | `curl -fsSL https://raw.githubusercontent.com/taypo/redial/master/install.sh \| sh` | run it again |
| Debian, Ubuntu | download the `.deb` from https://github.com/taypo/redial/releases and `sudo apt install ./redial_*.deb` | same, newer file |
| Fedora, RHEL | the `.rpm` from the releases page, `sudo dnf install ./redial-*.rpm` | same |
| Alpine | the `.apk` from the releases page, `sudo apk add --allow-untrusted ./redial_*.apk` | same |
| pip (Linux, macOS) | `pipx install redial`, `uv tool install redial` or `pip install redial` | `pipx upgrade redial`, `uv tool upgrade redial`, `pip install -U redial` |
| Go | `go install github.com/taypo/redial/cmd/redial@latest` | same |

The script installs to `~/.local/bin` (`REDIAL_INSTALL_DIR` changes it) and
removes an old pip-installed redial 0.x (`REDIAL_KEEP_PIP=1` keeps it).
redial on PyPI is the same Go binary from 1.0 on; upgrading an old pip
install with pip brings it to 1.0.

`mc` (Midnight Commander) is optional; redial uses it to browse files.

After installing, `redial agent install` puts this skill where coding agents
find it.
