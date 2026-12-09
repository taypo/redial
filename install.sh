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

# Stage the new binary next to where it goes and run it there: nothing is
# removed or replaced before it is known to run (macOS needs 13 or later,
# and a noexec /tmp cannot stop it), and the final step is a rename.
mkdir -p "$dir" || die "cannot create $dir"
staged="$dir/.redial.new.$$"
trap 'rm -rf "$tmp"; rm -f "$staged"' EXIT
trap 'exit 1' INT TERM
{ cp "$tmp/redial" "$staged" && chmod 0755 "$staged"; } || die "cannot write to $dir"
"$staged" version >/dev/null 2>&1 || die "the $os/$arch build of $tag does not run on this system"

# pip_managed FILE: whether a pip install of redial (any Python, a venv,
# --user, Debian's dist-packages) lists FILE: pip keeps its record under
# ../lib next to the bin directory. Nothing is run to find out.
pip_managed() {
	for rec in "$(dirname "$1")"/../lib/python*/site-packages/redial-*.dist-info/RECORD \
		"$(dirname "$1")"/../lib/python*/dist-packages/redial-*.dist-info/RECORD \
		"$(dirname "$1")"/../lib/python/site-packages/redial-*.dist-info/RECORD; do
		[ -f "$rec" ] && grep -q '/bin/redial,' "$rec" && return 0
	done
	return 1
}
# A redial another tool put at the destination stays that tool's, and
# anything the final rename would fail on stops the install here, before
# any cleanup.
if [ -d "$dir/redial" ]; then
	die "$dir/redial is a directory; move it away or set REDIAL_INSTALL_DIR"
elif [ -L "$dir/redial" ]; then
	die "$dir/redial is a link (from pipx, uv or another tool); upgrade it with that tool, or set REDIAL_INSTALL_DIR"
elif [ -e "$dir/redial" ] && pip_managed "$dir/redial"; then
	if ! grep -q 'from redial' "$dir/redial" 2>/dev/null; then
		die "$dir/redial is redial from pip; upgrade it with: pip install -U redial (or set REDIAL_INSTALL_DIR)"
	elif [ "${REDIAL_KEEP_PIP:-}" = 1 ]; then
		die "$dir/redial is redial 0.x from pip, kept by REDIAL_KEEP_PIP=1; set REDIAL_INSTALL_DIR to install elsewhere"
	fi
fi

# pip_redial PYTHON...: the redial version that Python's pip has installed
# ("" for none), with the files of that install in $tmp/pipfiles.
pip_redial() {
	"$@" -m pip show -f redial >"$tmp/pipshow" 2>/dev/null || : >"$tmp/pipshow"
	loc=$(sed -n 's/^Location: //p' "$tmp/pipshow")
	sed -n '/^Files:/,$p' "$tmp/pipshow" | sed '1d' | sed -n 's/^  *//p' |
		while IFS= read -r rel; do printf '%s/%s\n' "$loc" "$rel"; done >"$tmp/pipfiles"
	sed -n 's/^Version: //p' "$tmp/pipshow"
}
# quote WORD: WORD quoted for a shell.
quote() { printf "'%s'" "$(printf '%s' "$1" | sed "s/'/'\\\\''/g")"; }
# install_binary: put the staged binary in place and check that it runs.
install_binary() {
	mv -f "$staged" "$dir/redial" || die "cannot install to $dir/redial"
	v=$("$dir/redial" version 2>&1) || die "$dir/redial does not run: $v"
	installed=1
}

# pip_owns FILE: whether FILE is one of the files in $tmp/pipfiles.
pip_owns() {
	while IFS= read -r p; do
		# shellcheck disable=SC3013 # -ef: dash, bash, busybox and BSD sh have it
		[ "$p" -ef "$1" ] && return 0
	done <"$tmp/pipfiles"
	return 1
}

# The new binary goes in place first, so a failure there leaves any 0.x
# working. Only when pip's 0.x script sits at the destination itself is it
# removed first: uninstalling it afterwards would delete the new binary.
installed=
grep -q 'from redial' "$dir/redial" 2>/dev/null || install_binary

# Remove redial 0.x, the Python version. Only a script that pip lists as a
# file of an installed 0.x is removed: a leftover one could belong to a
# Python whose pip now has redial 1.x.
if [ "${REDIAL_KEEP_PIP:-}" != 1 ]; then
	# The destination is looked at too, even when it is not on PATH. The
	# list is built first: a literal ':' in the for list does not split.
	dirs="$PATH:$dir"
	oldifs=$IFS
	IFS=:
	set -f # a directory named like a pattern (venv[1]) is only itself
	for d in $dirs; do
		IFS=$oldifs
		f="$d/redial"
		[ -f "$f" ] && [ -x "$f" ] || continue
		grep -q 'from redial' "$f" 2>/dev/null || continue
		first=$(head -n 1 "$f" 2>/dev/null || true)
		case "$first" in
			'#!/bin/sh')
				# pip's launcher when the Python path has a space (quoted)
				# or is too long for #! (bare).
				py=$(sed -n -e "2s/^'''exec' \"\(.*\)\" \"\$0\" \"\$@\"\$/\1/p" \
					-e "2s/^'''exec' \([^ \"]*\) \"\$0\" \"\$@\"\$/\1/p" "$f")
				case "${py##*/}" in python* | pypy*) ;; *) continue ;; esac
				set -- "$py"
				;;
			'#!'*python* | '#!'*pypy*)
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
			cmd=
			for w in "$@"; do cmd="$cmd$(quote "$w") "; done
			say "could not remove it; run: ${cmd}-m pip uninstall -y redial"
		fi
	done
	set +f
	IFS=$oldifs
fi

[ -n "$installed" ] || install_binary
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
