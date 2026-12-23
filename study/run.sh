#!/bin/bash
# Runs Amiss on a list of modules.
#
#	study/run.sh study/heldout.txt out [seconds per module] [modules at a time]
#
# Writes out/<module>.json, out/<module>.err and out/done.txt. It downloads the
# modules and runs their tests, so use a container you can throw away.
set -u
list=$(realpath "$1")
mkdir -p "$2/src" "$2/bin"
out=$(realpath "$2")
git -C "$(dirname "$0")" rev-parse HEAD >"$out/commit.txt"
# A published module lacks the other modules its go.work names.
export out limit=${3:-180} GOWORK=off
(cd "$(dirname "$0")/.." && go build -o "$out/bin/amiss" .) || exit 1

one() {
	name=$(sed 's#^github.com/##; s#/#_#g' <<<"$1")
	src=$out/src/$name
	if [ ! -d "$src" ]; then
		tmp=$(mktemp -d)
		dir=$(cd "$tmp" && go mod init tmp 2>/dev/null; go mod download -json "$1@$2" | sed -n 's/.*"Dir": "\(.*\)".*/\1/p')
		rmdir "$tmp" 2>/dev/null || rm -r "$tmp"
		[ -n "$dir" ] || { echo "$name download failed" >>"$out/done.txt"; return; }
		cp -r "$dir" "$src" && chmod -R u+w "$src"
		# A published module's vendor folder is incomplete.
		[ -d "$src/vendor" ] && rm -r "$src/vendor"
	fi
	# Releases from before Go had modules need a go.mod.
	[ -f "$src/go.mod" ] || (cd "$src" && go mod init "$1" >/dev/null 2>&1)
	# Some published go.mod files need tidying before anything loads.
	(cd "$src" && go list -deps -test ./... >/dev/null 2>&1 || go mod tidy >/dev/null 2>&1)
	start=$(date +%s)
	timeout "$limit" "$out/bin/amiss" -v -j 1 -timeout 20s -json -C "$src" >"$out/$name.json" 2>"$out/$name.err"
	echo "$name exit=$? $(($(date +%s) - start))s" >>"$out/done.txt"
}
export -f one
xargs -P "${4:-4}" -L 1 bash -c 'one "$1" "$2"' _ <"$list"
