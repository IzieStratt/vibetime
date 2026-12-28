#!/bin/sh
# Installs the latest vibetime release for this user, no admin needed (macOS and Linux):
#   curl -fsSL https://raw.githubusercontent.com/IzieStratt/vibetime/main/scripts/install.sh | sh
set -eu

main() {
	base="${VIBETIME_DOWNLOAD_URL:-https://github.com/IzieStratt/vibetime/releases/latest/download}"
	dir="${VIBETIME_INSTALL_DIR:-$HOME/.local/bin}"

	case "$(uname -s)" in
	Linux) os=linux ;;
	Darwin) os=darwin ;;
	*) die "unsupported system $(uname -s): on Windows use install.ps1" ;;
	esac
	case "$(uname -m)" in
	x86_64 | amd64) arch=amd64 ;;
	arm64 | aarch64) arch=arm64 ;;
	i386 | i686) arch=386 ;;
	*) die "unsupported processor $(uname -m)" ;;
	esac

	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' EXIT
	curl -fsSL "$base/checksums.txt" -o "$tmp/checksums.txt"
	line=$(grep "  vibetime_.*_${os}_${arch}\.tar\.gz$" "$tmp/checksums.txt") || die "no release for $os $arch"
	file=${line##* }
	curl -fsSL "$base/$file" -o "$tmp/$file"
	if command -v sha256sum >/dev/null 2>&1; then
		got=$(sha256sum "$tmp/$file")
	else
		got=$(shasum -a 256 "$tmp/$file")
	fi
	[ "${got%% *}" = "${line%% *}" ] || die "checksum mismatch for $file, nothing installed"

	tar -xzf "$tmp/$file" -C "$tmp" vibetime
	mkdir -p "$dir"
	# Move into place: overwriting a running binary fails on Linux.
	cp "$tmp/vibetime" "$dir/.vibetime.new"
	chmod 755 "$dir/.vibetime.new"
	mv -f "$dir/.vibetime.new" "$dir/vibetime"
	echo "installed $("$dir/vibetime" version) to $dir/vibetime"

	"$dir/vibetime" service install || echo "couldn't start the service: run '$dir/vibetime serve' yourself"
	# This script arrives on stdin, so ask on the terminal. Without one, change nothing.
	if "$dir/vibetime" setup -h >/dev/null 2>&1; then
		if (: </dev/tty) 2>/dev/null; then
			"$dir/vibetime" setup </dev/tty || echo "run '$dir/vibetime setup' when you're ready"
		else
			echo "next: $dir/vibetime setup"
		fi
	else
		echo "next: add the plugin for your AI tool, see the README"
	fi
	case ":$PATH:" in
	*":$dir:"*) ;;
	*) echo "add $dir to your PATH to run 'vibetime' by name" ;;
	esac
}

die() {
	echo "vibetime install: $1" >&2
	exit 1
}

# Everything runs from here, so a half-downloaded script does nothing.
main
