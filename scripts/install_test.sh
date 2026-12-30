#!/bin/sh
# Tests scripts/install.sh against a local fake release. Run: sh scripts/install_test.sh
set -eu

root=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
tmp=$(mktemp -d "${TMPDIR:-/tmp}/failsweep-install-test.XXXXXX")
trap 'rm -rf "$tmp"' EXIT HUP INT TERM

os=$(uname -s)
case "$os" in
	Linux) os=linux ;;
	Darwin) os=darwin ;;
	*) echo "skipping install test on $os"; exit 0 ;;
esac

arch=$(uname -m)
case "$arch" in
	x86_64|amd64) arch=amd64 ;;
	arm64|aarch64) arch=arm64 ;;
	*) echo "skipping install test on $arch"; exit 0 ;;
esac

name=failsweep_${os}_${arch}
archive=$name.tar.gz

make_release() {
	dir=$1
	output=${2:-fake failsweep}
	rm -rf "$tmp/work/$name"
	mkdir -p "$dir" "$tmp/work/$name"
	printf '#!/bin/sh\necho "%s"\n' "$output" >"$tmp/work/$name/failsweep"
	chmod 755 "$tmp/work/$name/failsweep"
	tar -C "$tmp/work/$name" -czf "$dir/$archive" .
	if command -v sha256sum >/dev/null 2>&1; then
		(cd "$dir" && sha256sum "$archive" >checksums.txt)
	else
		(cd "$dir" && shasum -a 256 "$archive" >checksums.txt)
	fi
}

latest="$tmp/release/latest/download"
make_release "$latest"

FAILSWEEP_BASE_URL="file://$tmp/release" \
	FAILSWEEP_INSTALL_DIR="$tmp/bin" \
	sh "$root/scripts/install.sh" >"$tmp/output"

[ -x "$tmp/bin/failsweep" ] || { echo "binary was not installed"; exit 1; }
got=$("$tmp/bin/failsweep")
[ "$got" = "fake failsweep" ] || { echo "unexpected binary output: $got"; exit 1; }

versioned="$tmp/release/download/v0.1.0"
make_release "$versioned" "fake failsweep 0.1.0"

FAILSWEEP_BASE_URL="file://$tmp/release" \
	FAILSWEEP_VERSION=0.1.0 \
	FAILSWEEP_INSTALL_DIR="$tmp/bin-versioned" \
	sh "$root/scripts/install.sh" >"$tmp/output-versioned"
[ -x "$tmp/bin-versioned/failsweep" ] || { echo "versioned binary was not installed"; exit 1; }
got_versioned=$("$tmp/bin-versioned/failsweep")
[ "$got_versioned" = "fake failsweep 0.1.0" ] || { echo "unexpected versioned binary output: $got_versioned"; exit 1; }

bad="$tmp/bad/latest/download"
make_release "$bad"
printf '0000000000000000000000000000000000000000000000000000000000000000  %s\n' "$archive" >"$bad/checksums.txt"

if FAILSWEEP_BASE_URL="file://$tmp/bad" \
	FAILSWEEP_INSTALL_DIR="$tmp/bin-bad" \
	sh "$root/scripts/install.sh" >"$tmp/output-bad" 2>&1; then
	echo "installer accepted a bad checksum"
	exit 1
fi
[ ! -e "$tmp/bin-bad/failsweep" ] || { echo "installer kept a bad download"; exit 1; }

echo "install script tests passed"
