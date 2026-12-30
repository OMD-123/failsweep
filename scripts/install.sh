#!/bin/sh
# Downloads the failsweep binary for this computer and installs it.
#
#   curl -fsSL https://raw.githubusercontent.com/OMD-123/failsweep/main/scripts/install.sh | sh
#
# Environment variables:
#   FAILSWEEP_VERSION      release tag to install, such as v0.1.0 (default: latest)
#   FAILSWEEP_INSTALL_DIR  directory to install into (default: /usr/local/bin if
#                          writable, otherwise ~/.local/bin)
#   FAILSWEEP_BASE_URL     releases base URL (used by tests)
set -eu

repo=${FAILSWEEP_REPO:-OMD-123/failsweep}
base_url=${FAILSWEEP_BASE_URL:-https://github.com/$repo/releases}
version=${FAILSWEEP_VERSION:-latest}

fail() {
	printf 'failsweep install: %s\n' "$*" >&2
	exit 1
}

command -v curl >/dev/null 2>&1 || fail "curl is required"

os=$(uname -s)
case "$os" in
	Linux) os=linux ;;
	Darwin) os=darwin ;;
	MINGW*|MSYS*|CYGWIN*) os=windows ;;
	*) fail "unsupported operating system: $os" ;;
esac

if [ "$os" = windows ]; then
	command -v unzip >/dev/null 2>&1 || fail "unzip is required on Windows"
else
	command -v tar >/dev/null 2>&1 || fail "tar is required"
fi

arch=$(uname -m)
case "$arch" in
	x86_64|amd64) arch=amd64 ;;
	arm64|aarch64) arch=arm64 ;;
	*) fail "unsupported processor: $arch" ;;
esac

if [ "$version" = latest ]; then
	release_url="$base_url/latest/download"
else
	case "$version" in
		v*) ;;
		*) version="v$version" ;;
	esac
	release_url="$base_url/download/$version"
fi

ext=tar.gz
if [ "$os" = windows ]; then ext=zip; fi
name=failsweep_${os}_${arch}
archive=$name.$ext

tmp=$(mktemp -d "${TMPDIR:-/tmp}/failsweep-install.XXXXXX")
trap 'rm -rf "$tmp"' EXIT HUP INT TERM

curl -fsSL "$release_url/$archive" -o "$tmp/$archive" ||
	fail "could not download $release_url/$archive"
curl -fsSL "$release_url/checksums.txt" -o "$tmp/checksums.txt" ||
	fail "could not download $release_url/checksums.txt"

expected=$(awk -v file="$archive" '$2 == file { print $1; exit }' "$tmp/checksums.txt")
[ -n "$expected" ] || fail "no checksum for $archive in checksums.txt"

if command -v sha256sum >/dev/null 2>&1; then
	actual=$(sha256sum "$tmp/$archive" | awk '{ print $1 }')
elif command -v shasum >/dev/null 2>&1; then
	actual=$(shasum -a 256 "$tmp/$archive" | awk '{ print $1 }')
else
	fail "sha256sum or shasum is required to check the download"
fi
[ "$actual" = "$expected" ] || fail "checksum does not match for $archive"

binary=failsweep
if [ "$os" = windows ]; then binary=failsweep.exe; fi

mkdir -p "$tmp/unpacked"
if [ "$os" = windows ]; then
	unzip -q "$tmp/$archive" -d "$tmp/unpacked" || fail "could not unpack $archive"
else
	tar -xzf "$tmp/$archive" -C "$tmp/unpacked" || fail "could not unpack $archive"
fi
[ -f "$tmp/unpacked/$binary" ] || fail "$binary was not found in $archive"

if [ -n "${FAILSWEEP_INSTALL_DIR:-}" ]; then
	bindir=$FAILSWEEP_INSTALL_DIR
elif [ -d /usr/local/bin ] && [ -w /usr/local/bin ]; then
	bindir=/usr/local/bin
else
	bindir=${HOME:?HOME is not set}/.local/bin
fi

mkdir -p "$bindir" || fail "could not create $bindir"
cp "$tmp/unpacked/$binary" "$bindir/$binary"
chmod 755 "$bindir/$binary"

printf 'Installed failsweep to %s/%s\n' "$bindir" "$binary"
case ":${PATH:-}:" in
	*":$bindir:"*) ;;
	*)
		printf 'Add it to your PATH:\n  export PATH="%s:$PATH"\n' "$bindir"
		;;
esac
