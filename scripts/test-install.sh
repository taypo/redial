#!/bin/sh
# Tests install.sh against archives built by goreleaser (dist/), served from
# a local web server, with a fake pip-installed redial 0.x on PATH.
#
#   ./scripts/test-install.sh dist
set -eu

dist=$(cd "${1:?usage: test-install.sh <goreleaser dist dir>}" && pwd)
root=$(cd "$(dirname "$0")/.." && pwd)
tmp=$(mktemp -d)
cleanup() { [ -n "${server:-}" ] && kill "$server" 2>/dev/null; rm -rf "$tmp"; }
trap cleanup EXIT INT TERM

case "$(uname -s)" in Linux) os=linux ;; Darwin) os=darwin ;; FreeBSD) os=freebsd ;; esac
case "$(uname -m)" in x86_64 | amd64) arch=amd64 ;; aarch64 | arm64) arch=arm64 ;; esac

# Lay the archive out as a release: <base>/<tag>/<file>.
tag=v0.0.0-test
mkdir -p "$tmp/www/$tag"
src=$(find "$dist" -maxdepth 1 -name "redial_*_${os}_${arch}.tar.gz" | head -n 1)
cp "$src" "$tmp/www/$tag/redial_0.0.0-test_${os}_${arch}.tar.gz"
(cd "$tmp/www/$tag" && { sha256sum ./*.tar.gz 2>/dev/null || shasum -a 256 ./*.tar.gz; } | sed 's| \./| |' > checksums.txt)

port=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')
python3 -m http.server "$port" --bind 127.0.0.1 --directory "$tmp/www" >/dev/null 2>&1 &
server=$!
for _ in 1 2 3 4 5 6 7 8 9 10; do curl -fs "http://127.0.0.1:$port/" >/dev/null && break; sleep 0.3; done

# fake_python DIR VERSION FILE...: a python3 in DIR whose pip has redial
# VERSION with FILEs (relative to $tmp/lib); any other call is written to
# DIR/called.
mkdir -p "$tmp/lib"
fake_python() {
	d=$1 v=$2
	shift 2
	mkdir -p "$d"
	{
		# shellcheck disable=SC2016 # $3 and $@ belong to the fake
		printf '#!/bin/sh\nif [ "$3" = show ]; then\n'
		printf 'printf "Version: %s\\nLocation: %s\\nFiles:\\n"\n' "$v" "$tmp/lib"
		for f in "$@"; do printf 'echo "  %s"\n' "$f"; done
		# shellcheck disable=SC2016
		printf 'exit 0\nfi\necho "$@" > "%s/called"\n' "$d"
	} >"$d/python3"
	chmod +x "$d/python3"
}
# launcher DIR PYTHON: a pip 0.x launcher for redial in DIR.
launcher() {
	mkdir -p "$1"
	printf '#!%s\n# -*- coding: utf-8 -*-\nimport sys\nfrom redial.__main__ import main\n' "$2" >"$1/redial"
	chmod +x "$1/redial"
}

# redial 0.9 from pip: removed.
fake_python "$tmp/py" 0.9 ../pip/redial
launcher "$tmp/pip" "$tmp/py/python3"
# A 0.x launcher left where pip now has 1.0: kept, removing would take 1.0.
fake_python "$tmp/newpy" 1.0.0 ../stale/redial
launcher "$tmp/stale" "$tmp/newpy/python3"
# pip's /bin/sh launcher for a Python path with a space: removed.
fake_python "$tmp/my venv" 0.9 ../space/redial
mkdir -p "$tmp/space"
# shellcheck disable=SC2016
printf '#!/bin/sh\n'"'''"'exec'"'"' "%s" "$0" "$@"\n'"' '''"'\nimport sys\nfrom redial.__main__ import main\n' "$tmp/my venv/python3" >"$tmp/space/redial"
chmod +x "$tmp/space/redial"
# pip's /bin/sh launcher for a Python path too long for #!: removed.
fake_python "$tmp/longpy" 0.9 ../longdir/redial
mkdir -p "$tmp/longdir"
# shellcheck disable=SC2016
printf '#!/bin/sh\n'"'''"'exec'"'"' %s "$0" "$@"\n'"' '''"'\nimport sys\nfrom redial.__main__ import main\n' "$tmp/longpy/python3" >"$tmp/longdir/redial"
chmod +x "$tmp/longdir/redial"

# The install sees only the fake pip directory and a directory of links to
# the tools it needs, never the caller's PATH, the system bin directories or
# HOME: install.sh removes every pip redial it finds on PATH, and a machine
# running this test may have a real one, even in /usr/bin.
mkdir -p "$tmp/tools"
for t in sh curl tar gzip uname mktemp rm awk sha256sum shasum perl head grep mkdir install chmod cp mv cat sed tr basename dirname env find touch; do
	p=$(command -v "$t" 2>/dev/null) || continue
	case $p in /*) ln -s "$p" "$tmp/tools/$t" ;; esac
done
sandbox_path="$tmp/pip:$tmp/stale:$tmp/space:$tmp/longdir:$tmp/tools"
# Run it under dash when there is one: it is Ubuntu's sh and the strictest
# about set -u, so an unset variable fails here and not on a user's machine.
runner=$(command -v dash 2>/dev/null || command -v sh)

# A destination that cannot be written fails before anything is removed.
touch "$tmp/afile"
if env -i PATH="$sandbox_path" HOME="$tmp/home" REDIAL_VERSION=$tag REDIAL_INSTALL_DIR="$tmp/afile/bin" \
	REDIAL_DOWNLOAD_BASE="http://127.0.0.1:$port" "$runner" "$root/install.sh" 2>/dev/null; then
	echo "FAIL: installed into a path under a file"
	exit 1
fi
# So does a directory where the binary would go.
mkdir -p "$tmp/dirdest/redial"
if env -i PATH="$sandbox_path" HOME="$tmp/home" REDIAL_VERSION=$tag REDIAL_INSTALL_DIR="$tmp/dirdest" \
	REDIAL_DOWNLOAD_BASE="http://127.0.0.1:$port" "$runner" "$root/install.sh" 2>/dev/null; then
	echo "FAIL: installed over a directory"
	exit 1
fi
for d in py "my venv" longpy; do
	[ ! -e "$tmp/$d/called" ] || { echo "FAIL: removed redial 0.x before the install could work"; exit 1; }
done

# redial 0.9 from pip at the destination itself, which is not on PATH:
# removed before the new binary takes its place.
fake_python "$tmp/destpy" 0.9 ../bin/redial
launcher "$tmp/bin" "$tmp/destpy/python3"

env -i PATH="$sandbox_path" HOME="$tmp/home" REDIAL_VERSION=$tag REDIAL_INSTALL_DIR="$tmp/bin" \
	REDIAL_DOWNLOAD_BASE="http://127.0.0.1:$port" "$runner" "$root/install.sh"

"$tmp/bin/redial" --version | grep -q '^redial ' || { echo "FAIL: installed binary does not run"; exit 1; }
grep -q -- '-m pip uninstall -y redial' "$tmp/py/called" || { echo "FAIL: pip 0.9 not removed"; exit 1; }
grep -q -- '-m pip uninstall -y redial' "$tmp/my venv/called" || { echo "FAIL: pip 0.9 behind a /bin/sh launcher not removed"; exit 1; }
grep -q -- '-m pip uninstall -y redial' "$tmp/longpy/called" || { echo "FAIL: pip 0.9 behind a long-path launcher not removed"; exit 1; }
grep -q -- '-m pip uninstall -y redial' "$tmp/destpy/called" || { echo "FAIL: pip 0.9 at the destination not removed"; exit 1; }
[ ! -e "$tmp/newpy/called" ] || { echo "FAIL: uninstalled through a stale 0.x launcher where pip has 1.0"; exit 1; }
[ -z "$(find "$tmp/bin" -name '.redial.new.*')" ] || { echo "FAIL: staged binary left behind"; exit 1; }

# A destination named like a glob is only itself: the 0.x in venv1 is not
# the destination venv[1].
fake_python "$tmp/globpy" 0.9 ../venv1/bin/redial
launcher "$tmp/venv1/bin" "$tmp/globpy/python3"
env -i PATH="$tmp/tools" HOME="$tmp/home" REDIAL_VERSION=$tag REDIAL_INSTALL_DIR="$tmp/venv[1]/bin" \
	REDIAL_DOWNLOAD_BASE="http://127.0.0.1:$port" "$runner" "$root/install.sh" >/dev/null
[ ! -e "$tmp/globpy/called" ] || { echo "FAIL: removed a 0.x matched by a glob-like destination"; exit 1; }
[ -x "$tmp/venv[1]/bin/redial" ] || { echo "FAIL: not installed to a glob-like destination"; exit 1; }

# A redial that pip (any Python: its record sits under ../lib) or a tool
# like pipx (a link) put at the destination is left to them.
mkdir -p "$tmp/prefix/bin" "$tmp/prefix/lib/python3.13/site-packages/redial-1.0.0.dist-info" "$tmp/linkbin"
echo pip-owned >"$tmp/prefix/bin/redial"
echo '../../../bin/redial,sha256=x,10' >"$tmp/prefix/lib/python3.13/site-packages/redial-1.0.0.dist-info/RECORD"
ln -s "$tmp/prefix/bin/redial" "$tmp/linkbin/redial"
for d in "$tmp/prefix/bin" "$tmp/linkbin"; do
	if env -i PATH="$tmp/tools" HOME="$tmp/home" REDIAL_VERSION=$tag REDIAL_INSTALL_DIR="$d" \
		REDIAL_DOWNLOAD_BASE="http://127.0.0.1:$port" "$runner" "$root/install.sh" 2>/dev/null; then
		echo "FAIL: replaced the redial another tool installed in $d"
		exit 1
	fi
done
{ [ "$(cat "$tmp/prefix/bin/redial")" = pip-owned ] && [ -L "$tmp/linkbin/redial" ]; } ||
	{ echo "FAIL: a redial from pip or pipx was overwritten"; exit 1; }

# A bad checksum must stop the install.
echo "0000  redial_0.0.0-test_${os}_${arch}.tar.gz" > "$tmp/www/$tag/checksums.txt"
if env -i PATH="$sandbox_path" HOME="$tmp/home" REDIAL_VERSION=$tag REDIAL_INSTALL_DIR="$tmp/bin2" \
	REDIAL_DOWNLOAD_BASE="http://127.0.0.1:$port" "$runner" "$root/install.sh" 2>/dev/null; then
	echo "FAIL: installed despite a checksum mismatch"
	exit 1
fi
[ ! -e "$tmp/bin2/redial" ] || { echo "FAIL: binary written despite a checksum mismatch"; exit 1; }

echo "install.sh: ok"
