#!/bin/sh
# Installs redial from its GitHub release.
#
#   curl -fsSL https://raw.githubusercontent.com/taypo/redial/master/install.sh | sh
#
# Environment:
#   REDIAL_VERSION        a release tag such as v1.0.0 (default: the latest)
#   REDIAL_INSTALL_DIR    where the binary goes (default: ~/.local/bin)
#   REDIAL_DOWNLOAD_BASE  release download URL, for testing
#   REDIAL_KEEP_PIP=1     do not remove a pip-installed redial 0.x
set -eu

repo="taypo/redial"
base="${REDIAL_DOWNLOAD_BASE:-https://github.com/$repo/releases/download}"
dir="${REDIAL_INSTALL_DIR:-$HOME/.local/bin}"

say() { printf 'redial: %s\n' "$*"; }
die() { printf 'redial: %s\n' "$*" >&2; exit 1; }

need() { command -v "$1" >/dev/null 2>&1 || die "needs $1"; }
need curl
need tar
need uname

case "$(uname -s)" in
	Linux) os=linux ;;
	Darwin) os=darwin ;;
	FreeBSD) os=freebsd ;;
	*) die "unsupported system: $(uname -s)" ;;
esac
case "$(uname -m)" in
	x86_64 | amd64) arch=amd64 ;;
	aarch64 | arm64) arch=arm64 ;;
	*) die "unsupported architecture: $(uname -m)" ;;
esac

tag="${REDIAL_VERSION:-}"
if [ -z "$tag" ]; then
	# The latest release page redirects to .../releases/tag/<tag>.
	url=$(curl -fsSLI -o /dev/null -w '%{url_effective}' "https://github.com/$repo/releases/latest") ||
		die "cannot find the latest release"
	tag=${url##*/}
fi
version=${tag#v}
archive="redial_${version}_${os}_${arch}.tar.gz"

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT INT TERM

say "downloading $tag for $os/$arch"
curl -fsSL -o "$tmp/$archive" "$base/$tag/$archive" || die "cannot download $base/$tag/$archive"
curl -fsSL -o "$tmp/checksums.txt" "$base/$tag/checksums.txt" || die "cannot download checksums.txt"

want=$(awk -v f="$archive" '$2 == f { print $1 }' "$tmp/checksums.txt")
[ -n "$want" ] || die "$archive is not in checksums.txt"
if command -v sha256sum >/dev/null 2>&1; then
	got=$(sha256sum "$tmp/$archive" | awk '{ print $1 }')
else
	got=$(shasum -a 256 "$tmp/$archive" | awk '{ print $1 }')
fi
[ "$got" = "$want" ] || die "checksum mismatch for $archive"

tar -xzf "$tmp/$archive" -C "$tmp" redial

# Remove redial 0.x, the Python version, before installing: pip may have put
# its script at the very path the new binary goes to, and uninstalling it
# afterwards would delete the new binary.
if [ "${REDIAL_KEEP_PIP:-}" != 1 ]; then
	oldifs=$IFS
	IFS=:
	for d in $PATH; do
		IFS=$oldifs
		f="$d/redial"
		[ -f "$f" ] || continue
		first=$(head -n 1 "$f" 2>/dev/null || true)
		case "$first" in
			'#!'*python*) ;;
			*) continue ;;
		esac
		grep -q 'from redial' "$f" 2>/dev/null || continue
		py=${first#\#!}
		say "removing redial 0.x (pip) at $f"
		# $py may be "/usr/bin/env python3": split it on purpose.
		# shellcheck disable=SC2086
		if ! $py -m pip uninstall -y redial >/dev/null 2>&1; then
			say "could not remove it; run: $py -m pip uninstall -y redial"
		fi
	done
	IFS=$oldifs
fi

mkdir -p "$dir"
install -m 0755 "$tmp/redial" "$dir/redial" 2>/dev/null || {
	cp "$tmp/redial" "$dir/redial"
	chmod 0755 "$dir/redial"
}
say "installed $("$dir/redial" --version) to $dir/redial"

case ":$PATH:" in
	*":$dir:"*) ;;
	*) say "$dir is not on your PATH; add it, e.g. echo 'export PATH=\"$dir:\$PATH\"' >> ~/.profile" ;;
esac
case "${SHELL:-}" in
	*/fish | fish) say "shell completion: add  redial completion fish | source  to ~/.config/fish/config.fish" ;;
	*/bash | bash) say "shell completion: add  source <(redial completion bash)  to ~/.bashrc" ;;
	*) say "shell completion: add  source <(redial completion zsh)  to ~/.zshrc (bash: completion bash in ~/.bashrc; fish: redial completion fish | source)" ;;
esac
