#!/bin/sh
# Exports clean GDT_CSUM and deterministic crash-cut images from the Go M8b
# tests and checks them with pinned e2fsprogs 1.47.2 inside Docker. The raw
# crash image is preserved and hashed before recovery; e2fsck -fy runs on a
# copy, followed by a clean e2fsck -fn and an independent debugfs tree match.
set -eu
IMAGE=alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
command -v docker >/dev/null || { echo "check-uninit-mutations: docker not found; this gate cannot be skipped" >&2; exit 1; }
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
(cd "$repo" && GOOS_EXT4_UNINIT_EXPORT="$work" go test -count=1 -run '^TestQAUninitExportImages$' ./userspace/ext4)
for name in clean-uninit crash-uninit crash-uninit-wide; do
	[ -s "$work/$name.img" ] && [ -s "$work/$name.manifest.tsv" ] || {
		echo "check-uninit-mutations: export missing $name" >&2
		exit 1
	}
done
# shellcheck disable=SC2086
tar -C "$work" -cf - clean-uninit.img clean-uninit.manifest.tsv crash-uninit.img crash-uninit.manifest.tsv \
	crash-uninit-wide.img crash-uninit-wide.manifest.tsv \
	| docker run --rm -i ${DOCKER_FLAGS:-} --platform linux/amd64 "$IMAGE" sh -c '
set -eu
for try in 1 2 3; do
	apk add -q e2fsprogs e2fsprogs-extra >/tmp/apk.log 2>&1 && break
	[ "$try" -lt 3 ] || { cat /tmp/apk.log >&2; exit 1; }
	sleep 5
done
mke2fs -V 2>&1 | grep -q "^mke2fs 1.47.2 " || { echo "unexpected e2fsprogs: $(mke2fs -V 2>&1 | head -1)" >&2; exit 1; }
mkdir /w && cd /w && tar xf -
clean() {
	if ! e2fsck -fn "$1" >"$1.fsck" 2>&1 ||
		grep -qv -e "^e2fsck " -e "^Pass [1-5]:" -e ": [0-9]*/[0-9]* files" "$1.fsck"; then
		echo "e2fsck -fn reported problems in $1:" >&2; cat "$1.fsck" >&2; exit 1
	fi
}
same() {
	rm -rf "$1.tree" && mkdir "$1.tree"
	debugfs -R "rdump / $1.tree" "$1" >/dev/null 2>"$1.debugfs"
	rm -rf "$1.tree/lost+found"
	(cd "$1.tree" && find . -mindepth 1 | LC_ALL=C sort | while IFS= read -r p; do
		if [ -L "$p" ]; then printf "symlink\t%s\t%s\n" "$p" "$(readlink "$p")";
		elif [ -d "$p" ]; then printf "dir\t%s\n" "$p";
		else printf "file\t%s\t%s\t%s\n" "$p" "$(stat -c %s "$p")" "$(sha256sum <"$p" | cut -d" " -f1)"; fi
	done) >"$1.linux.tsv"
	if ! cmp -s "$1.linux.tsv" "$2"; then
		echo "debugfs tree differs from manifest for $1:" >&2; diff "$2" "$1.linux.tsv" | head -30 >&2; exit 1
	fi
}

clean clean-uninit.img
same clean-uninit.img clean-uninit.manifest.tsv
echo "clean-uninit: e2fsck -fn clean, debugfs tree matches GoOS manifest"

for name in crash-uninit crash-uninit-wide; do
	raw_before=$(sha256sum "$name.img" | awk "{print \$1}")
	cp "$name.img" recovered.img
	rc=0
	e2fsck -fy recovered.img >recovered.replay 2>&1 || rc=$?
	if [ "$rc" -gt 1 ] ||
		grep -qv -e "^e2fsck " -e "^Pass [1-5]:" -e ": [0-9]*/[0-9]* files" -e ": recovering journal" \
			-e "^Superblock needs_recovery flag is clear, but journal has data\.$" \
			-e "^Run journal anyway? yes$" \
			-e "^$" -e ": \*\*\*\*\* FILE SYSTEM WAS MODIFIED \*\*\*\*\*$" \
			-e "^Clearing orphaned inode [0-9]* (uid=0, gid=0, mode=0[0-7]*, size=[0-9]*)$" \
			-e "^Truncating orphaned inode [0-9]* (uid=0, gid=0, mode=0[0-7]*, size=[0-9]*)$" recovered.replay; then
		echo "e2fsck -fy did more than recovery on $name.img:" >&2; cat recovered.replay >&2; exit 1
	fi
	clean recovered.img
	same recovered.img "$name.manifest.tsv"
	raw_after=$(sha256sum "$name.img" | awk "{print \$1}")
	[ "$raw_before" = "$raw_after" ] || { echo "raw $name image was modified" >&2; exit 1; }
	echo "$name: raw preserved and hashed; e2fsck -fy replayed copy; e2fsck -fn clean; debugfs tree matches GoOS recovery"
done
'
