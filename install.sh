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
# Nothing is removed or replaced before the new binary is known to run here
# (macOS needs 13 or later).
"$tmp/redial" version >/dev/null 2>&1 || die "the $os/$arch build of $tag does not run on this system"

# pip_redial PYTHON...: the redial version that Python's pip has installed
# ("" for none), with the files of that install in $tmp/pipfiles.
pip_redial() {
	"$@" -m pip show -f redial >"$tmp/pipshow" 2>/dev/null || : >"$tmp/pipshow"
	loc=$(sed -n 's/^Location: //p' "$tmp/pipshow")
	sed -n '/^Files:/,$p' "$tmp/pipshow" | sed '1d' | sed -n 's/^  *//p' |
		while IFS= read -r rel; do printf '%s/%s\n' "$loc" "$rel"; done >"$tmp/pipfiles"
	sed -n 's/^Version: //p' "$tmp/pipshow"
}
# pip_owns FILE: whether FILE is one of the files in $tmp/pipfiles.
pip_owns() {
	while IFS= read -r p; do
		# shellcheck disable=SC3013 # -ef: dash, bash, busybox and BSD sh have it
		[ "$p" -ef "$1" ] && return 0
	done <"$tmp/pipfiles"
	return 1
}

# A pip-installed redial 1.x at the destination is pip's to upgrade.
if [ -e "$dir/redial" ] && command -v python3 >/dev/null 2>&1; then
	v=$(pip_redial python3)
	case "$v" in
		'' | 0.*) ;;
		*) if pip_owns "$dir/redial"; then
			die "$dir/redial is redial $v from pip; upgrade it with: python3 -m pip install -U redial (or set REDIAL_INSTALL_DIR)"
		fi ;;
	esac
fi

# Remove redial 0.x, the Python version, before installing: pip may have put
# its script at the very path the new binary goes to, and uninstalling it
# afterwards would delete the new binary. Only a script that pip lists as a
# file of an installed 0.x is removed: a leftover one could belong to a
# Python whose pip now has redial 1.x.
if [ "${REDIAL_KEEP_PIP:-}" != 1 ]; then
	oldifs=$IFS
	IFS=:
	for d in $PATH; do
		IFS=$oldifs
		f="$d/redial"
		[ -f "$f" ] || continue
		grep -q 'from redial' "$f" 2>/dev/null || continue
		first=$(head -n 1 "$f" 2>/dev/null || true)
		case "$first" in
			'#!/bin/sh')
				# pip's launcher for a Python path with a space in it.
				py=$(sed -n "2s/^'''exec' \"\(.*\)\" \"\$0\" \"\$@\"\$/\1/p" "$f")
				[ -n "$py" ] || continue
				set -- "$py"
				;;
			'#!'*python*)
				# "/usr/bin/env python3" is split on purpose.
				# shellcheck disable=SC2086
				set -- ${first#\#!}
				;;
			*) continue ;;
		esac
		case "$(pip_redial "$@")" in
			0.*) ;;
			*) continue ;;
		esac
		pip_owns "$f" || continue
		say "removing redial 0.x (pip) at $f"
		if ! "$@" -m pip uninstall -y redial >/dev/null 2>&1; then
			say "could not remove it; run: $* -m pip uninstall -y redial"
		fi
	done
	IFS=$oldifs
fi

mkdir -p "$dir"
install -m 0755 "$tmp/redial" "$dir/redial" 2>/dev/null || {
	cp "$tmp/redial" "$dir/redial"
	chmod 0755 "$dir/redial"
}
v=$("$dir/redial" version 2>&1) || die "$dir/redial does not run: $v"
say "installed $v to $dir/redial"

case ":$PATH:" in
	*":$dir:"*) ;;
	*) say "$dir is not on your PATH; add it, e.g. echo 'export PATH=\"$dir:\$PATH\"' >> ~/.profile" ;;
esac
case "${SHELL:-}" in
	*/fish | fish) say "shell completion: add  redial completion fish | source  to ~/.config/fish/config.fish" ;;
	*/bash | bash) say "shell completion: add  source <(redial completion bash)  to ~/.bashrc" ;;
	*) say "shell completion: add  source <(redial completion zsh)  to ~/.zshrc after compinit (bash: completion bash in ~/.bashrc; fish: redial completion fish | source)" ;;
esac
