#!/bin/sh
# Checks the ext4 partition tests/boot/unix-metadata.sh extracted after the
# guest's clean unmount with pinned e2fsprogs. debugfs observes native and
# Linux metadata independently of the GoOS decoders; e2fsck -fn must be clean.
set -eu
IMAGE=alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8
dir=${1:?directory with metadata.img required}
[ -f "$dir/metadata.img" ] || { echo "check-unix-metadata: $dir lacks metadata.img" >&2; exit 1; }
command -v docker >/dev/null || { echo "check-unix-metadata: docker not found; this gate cannot be skipped" >&2; exit 1; }
# shellcheck disable=SC2086
tar -C "$dir" -cf - metadata.img | docker run --rm -i ${DOCKER_FLAGS:-} --platform linux/amd64 "$IMAGE" sh -c '
set -eu
for try in 1 2 3; do
	apk add -q e2fsprogs e2fsprogs-extra >/tmp/apk.log 2>&1 && break
	[ "$try" -lt 3 ] || { echo "apk add e2fsprogs e2fsprogs-extra failed 3 times:" >&2; cat /tmp/apk.log >&2; exit 1; }
	sleep 5
done
mke2fs -V 2>&1 | grep -q "^mke2fs 1.47.2 " || { echo "unexpected e2fsprogs: $(mke2fs -V 2>&1 | head -1)" >&2; exit 1; }
mkdir /w && cd /w && tar xf -
meta() { debugfs -R "stat $1" metadata.img 2>&1; }
check() { # path type mode uid gid
	value=$(meta "$1")
	printf "%s\n" "$value" | grep -Eq "Type: +$2 +Mode: +0*$3([[:space:]]|$)" || { echo "bad type/mode for $1 (want $2 $3):" >&2; printf "%s\n" "$value" >&2; exit 1; }
	printf "%s\n" "$value" | grep -Eq "User: +$4 +Group: +$5([[:space:]]|$)" || { echo "bad ownership for $1 (want $4:$5):" >&2; printf "%s\n" "$value" >&2; exit 1; }
}
# debugfs 1.47.2 prints uint32 uid_t/gid_t through signed int32 fields.
check /meta/native.txt regular 755 0 -1
check /meta/dir directory 1750 -294967293 -294967294
check /meta-linux/meta-kept regular 640 0 0
value=$(meta /meta-linux/meta-kept)
printf "%s\n" "$value" | grep -q "atime: 0x069f6bc7:34fb5e38" || { echo "meta-kept atime lost nanoseconds:" >&2; printf "%s\n" "$value" >&2; exit 1; }
printf "%s\n" "$value" | grep -q "mtime: 0x0d3ed78e:4f790d54" || { echo "meta-kept mtime lost nanoseconds:" >&2; printf "%s\n" "$value" >&2; exit 1; }
[ "$(debugfs -R "cat /meta/native.txt" metadata.img 2>/dev/null)" = "native" ] || { echo "native.txt content changed" >&2; exit 1; }
[ "$(debugfs -R "cat /meta-linux/meta-kept" metadata.img 2>/dev/null)" = "kept" ] || { echo "meta-kept content changed" >&2; exit 1; }
[ "$(debugfs -R "cat /hello.txt" metadata.img 2>/dev/null)" = "hello ext4" ] || { echo "untouched canonical fixture data changed" >&2; exit 1; }
if ! e2fsck -fn metadata.img >/tmp/fsck.log 2>&1; then
	echo "e2fsck -fn failed on extracted metadata image:" >&2; cat /tmp/fsck.log >&2; exit 1
fi
if grep -qv -e "^e2fsck " -e "^Pass [1-5]" -e ": [0-9]*/[0-9]* files" /tmp/fsck.log; then
	echo "e2fsck -fn reported problems on extracted metadata image:" >&2; cat /tmp/fsck.log >&2; exit 1
fi
echo "unix-metadata debugfs/e2fsck: modes, ownership, nanosecond times and clean image verified"
'
