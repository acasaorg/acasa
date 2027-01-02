#!/bin/sh
# Installs acasa on this server, or finishes an installation that was interrupted.
#
#   curl -fsSL @SCRIPT@/install.sh | sh
#   curl -fsSL @SCRIPT@/install.sh | sh -s -- --port 8080
#
# It downloads one archive, compares it with the checksum below, and starts
# "acasa install" from it, which checks this server before it changes anything.
# Only that last step gets root rights. No packages are installed or upgraded.
#
# "make install-script" fills in the words between two @.

set -eu

version='@VERSION@'
site='@SITE@'
sha256_amd64='@SHA256_AMD64@'
sha256_arm64='@SHA256_ARM64@'

fail() {
	printf 'acasa was not installed: %s\n' "$1" >&2
	exit 1
}

has() { command -v "$1" >/dev/null 2>&1; }

# fetch gives up when nothing arrives for 30 seconds, but never on a slow download.
fetch() {
	if has curl; then
		progress=--silent
		if [ -t 2 ]; then progress=--progress-bar; fi
		curl --fail --show-error --location "$progress" --retry 3 --connect-timeout 15 \
			--speed-limit 1 --speed-time 30 --output "$2" "$1"
	elif has wget; then
		wget -q -T 30 -O "$2" "$1"
	else
		fail 'it needs curl or wget to download.'
	fi
}

# as_root runs a command with root rights. sudo asks for the password in the
# terminal, also when this script comes through a pipe.
as_root() {
	if [ "$(id -u)" = 0 ]; then
		"$@"
	elif has sudo; then
		sudo "$@"
	elif has doas; then
		doas "$@"
	elif has run0; then
		run0 "$@"
	else
		fail 'it needs root rights, and found no sudo, doas or run0. Run it again as root.'
	fi
}

# Everything is in here, and the last line starts it. So half a download of this
# script does nothing. The braces are for a script that ends inside that line.
main() {
	[ "$(uname -s)" = Linux ] || fail 'acasa runs only on Linux servers.'
	case $(uname -m) in
	x86_64 | amd64) processor=amd64 sha256=$sha256_amd64 ;;
	aarch64 | arm64) processor=arm64 sha256=$sha256_arm64 ;;
	*) fail "there is no acasa for this processor ($(uname -m)), only for amd64 and arm64." ;;
	esac
	[ -n "$sha256" ] || fail "there is no acasa for this processor ($processor) yet."
	# "acasa install" checks everything else. This only saves a useless download.
	[ -d /run/systemd/system ] || fail "systemd isn't running this server, and acasa can't start without it."
	for tool in tar gzip sha256sum mktemp; do
		has "$tool" || fail "the program $tool is missing."
	done

	# Not /tmp: it is often in memory, and an archive takes a lot of it.
	folder=$(mktemp -d "${TMPDIR:-/var/tmp}/acasa.XXXXXXXX")
	trap 'rm -rf "$folder"' EXIT
	trap 'exit 130' HUP INT TERM

	printf 'Downloading acasa %s for %s\n' "$version" "$processor"
	fetch "$site/$version/acasa-$version-linux-$processor.tar.gz" "$folder/acasa.tar.gz" ||
		fail 'the download failed. Is this server connected to the internet?'
	printf '%s  %s\n' "$sha256" "$folder/acasa.tar.gz" | sha256sum -c >/dev/null 2>&1 ||
		fail 'the download is damaged, or somebody has changed it. Please try again.'
	tar -xzf "$folder/acasa.tar.gz" -C "$folder"
	"$folder/acasa/bin/acasa" version >/dev/null 2>&1 ||
		fail "no program may run from $folder. Set TMPDIR to another folder and try again."
	as_root "$folder/acasa/bin/acasa" install "$@"
}

{ main "$@"; }
