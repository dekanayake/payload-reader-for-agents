#!/bin/sh
# Install or uninstall datamap (https://github.com/dekanayake/payload-reader-for-agents).
#
# Install the latest release into ~/.local/bin:
#   curl -fsSL https://raw.githubusercontent.com/dekanayake/payload-reader-for-agents/main/install.sh | sh
# Options (after "sh -s --" when piping):
#   --version vX.Y.Z   install that release instead of the latest
#   --dir DIR          install into DIR instead of ~/.local/bin
#   --uninstall        remove the datamap binary from DIR
#   --purge            with --uninstall: also delete the indexes the MCP
#                      server made (~/Library/Caches/datamap on macOS,
#                      ~/.cache/datamap on Linux)
#
# The script never uses sudo. It downloads the release archive and
# checksums.txt from GitHub Releases, checks the SHA-256 before installing,
# and only ever writes or deletes DIR/datamap (plus the cache folder above
# with --purge).
set -eu

REPO="dekanayake/payload-reader-for-agents"
# DATAMAP_BASE_URL is for testing against a local build (file:///.../dist).
BASE_URL="${DATAMAP_BASE_URL:-https://github.com/$REPO/releases/download}"
dir="${DATAMAP_INSTALL_DIR:-$HOME/.local/bin}"
version=""
action="install"
purge=""

say() { printf '%s\n' "$*"; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }
usage() {
	cat <<USAGE
Install or uninstall datamap (https://github.com/$REPO).

  curl -fsSL https://raw.githubusercontent.com/$REPO/main/install.sh | sh -s -- [options]

  --version vX.Y.Z   install that release instead of the latest
  --dir DIR          install into DIR instead of ~/.local/bin
  --uninstall        remove the datamap binary from DIR
  --purge            with --uninstall: also delete the indexes the MCP server made
USAGE
}

while [ $# -gt 0 ]; do
	case "$1" in
	--version) [ $# -ge 2 ] || die "--version needs a value"; version="$2"; shift 2 ;;
	--version=*) version="${1#*=}"; shift ;;
	--dir) [ $# -ge 2 ] || die "--dir needs a value"; dir="$2"; shift 2 ;;
	--dir=*) dir="${1#*=}"; shift ;;
	--uninstall) action="uninstall"; shift ;;
	--purge) purge=1; shift ;;
	-h | --help) usage; exit 0 ;;
	*) die "unknown option: $1 (see --help)" ;;
	esac
done

target="$dir/datamap"
[ -z "$purge" ] || [ "$action" = uninstall ] || die "--purge only goes with --uninstall"

# Same folder as Go's os.UserCacheDir()/datamap, where `datamap mcp` keeps indexes.
cache_dir() {
	if [ "$(uname -s)" = Darwin ]; then
		printf '%s\n' "$HOME/Library/Caches/datamap"
	else
		printf '%s\n' "${XDG_CACHE_HOME:-$HOME/.cache}/datamap"
	fi
}

purge_cache() {
	c=$(cache_dir)
	case "$c" in */datamap) ;; *) die "unexpected cache folder $c; not deleting it" ;; esac
	if [ -d "$c" ]; then
		rm -rf "$c"
		say "Removed the indexes the MCP server made: $c"
	fi
}

uninstall() {
	if [ ! -e "$target" ]; then
		say "datamap is not installed in $dir."
		if command -v brew >/dev/null 2>&1 && brew list --formula datamap >/dev/null 2>&1; then
			say "It was installed with Homebrew: run  brew uninstall datamap"
		elif command -v datamap >/dev/null 2>&1; then
			say "Another copy is on your PATH at $(command -v datamap); rerun with --dir $(dirname "$(command -v datamap)")"
		fi
		[ -z "$purge" ] || purge_cache
		exit 0
	fi
	# Only delete a file that is really datamap. Check its contents for the
	# program's own package name instead of running it.
	if ! LC_ALL=C grep -aq 'payload-reader-for-agents/internal/query' "$target"; then
		die "$target is not the datamap binary; not deleting it"
	fi
	rm -f "$target"
	say "Removed $target."
	if [ -n "$purge" ]; then
		purge_cache
	elif [ -d "$(cache_dir)" ]; then
		say "Indexes the MCP server made are still in $(cache_dir); rerun with --uninstall --purge to delete them."
	fi
	say "Indexes, regex configs and exports you made yourself with -db/-out are your files and were not touched."
}

install() {
	command -v curl >/dev/null 2>&1 || die "curl is required"
	command -v tar >/dev/null 2>&1 || die "tar is required"

	case "$(uname -s)" in
	Linux) os=linux ;;
	Darwin) os=darwin ;;
	*) die "unsupported OS $(uname -s); on Windows download the .zip from https://github.com/$REPO/releases" ;;
	esac
	case "$(uname -m)" in
	x86_64 | amd64) arch=amd64 ;;
	arm64 | aarch64) arch=arm64 ;;
	*) die "unsupported CPU $(uname -m)" ;;
	esac

	if [ -z "$version" ]; then
		# The /latest page redirects to /tag/vX.Y.Z; no API token or rate limit.
		latest=$(curl -fsSLI --proto '=https' -o /dev/null -w '%{url_effective}' "https://github.com/$REPO/releases/latest") ||
			die "could not reach GitHub to find the latest release"
		version="${latest##*/}"
	fi
	case "$version" in v*) ;; *) version="v$version" ;; esac
	printf '%s\n' "$version" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+$' || die "bad version '$version' (want vX.Y.Z)"

	archive="datamap_${version#v}_${os}_${arch}.tar.gz"
	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' EXIT INT TERM

	say "Downloading $archive ($version)..."
	curl -fsSL --proto '=https,file' -o "$tmp/$archive" "$BASE_URL/$version/$archive" || die "download failed: $BASE_URL/$version/$archive"
	curl -fsSL --proto '=https,file' -o "$tmp/checksums.txt" "$BASE_URL/$version/checksums.txt" || die "download failed: checksums.txt"

	want=$(awk -v f="$archive" '$2 == f { print $1 }' "$tmp/checksums.txt")
	[ -n "$want" ] || die "$archive is not listed in checksums.txt"
	if command -v sha256sum >/dev/null 2>&1; then
		got=$(sha256sum "$tmp/$archive" | cut -d' ' -f1)
	elif command -v shasum >/dev/null 2>&1; then
		got=$(shasum -a 256 "$tmp/$archive" | cut -d' ' -f1)
	else
		die "need sha256sum or shasum to verify the download"
	fi
	[ "$got" = "$want" ] || die "checksum mismatch for $archive (got $got, want $want); not installing"

	mkdir -p "$tmp/x"
	tar -xzf "$tmp/$archive" -C "$tmp/x" datamap
	mkdir -p "$dir"
	# Copy then rename, so a running datamap is never half-overwritten.
	cp "$tmp/x/datamap" "$target.new.$$"
	chmod 755 "$target.new.$$"
	mv -f "$target.new.$$" "$target"

	say "Installed $("$target" version) to $target"
	case ":$PATH:" in
	*":$dir:"*) ;;
	*) say "Add it to your PATH:  export PATH=\"$dir:\$PATH\"   (put that line in ~/.zshrc or ~/.bashrc)" ;;
	esac
	say "Try it:     datamap index -log your.log -db your.db && datamap tool -db your.db overview"
	say "Uninstall:  curl -fsSL https://raw.githubusercontent.com/$REPO/main/install.sh | sh -s -- --uninstall"
}

"$action"
