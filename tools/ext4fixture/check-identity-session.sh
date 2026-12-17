#!/bin/sh
# Checks the partition tests/boot/identity-session.sh copied out of a GoOS
# guest with the pinned e2fsprogs build. The account created the directory
# /alice/made and the file /alice/made/f.txt with UID 70000, GID 80000 and mode
# 0644; debugfs must report exactly that, independent of the GoOS decoders.
set -eu
IMAGE=alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8
dir=${1:?directory with alice.img required}
[ -f "$dir/alice.img" ] || { echo "check-identity-session: $dir lacks alice.img" >&2; exit 1; }
command -v docker >/dev/null || { echo "check-identity-session: docker not found; this gate cannot be skipped" >&2; exit 1; }
tar -C "$dir" -cf - alice.img | docker run --rm -i ${DOCKER_FLAGS:-} --platform linux/amd64 "$IMAGE" sh -c '
set -eu
for try in 1 2 3; do
	apk add -q e2fsprogs e2fsprogs-extra >/tmp/apk.log 2>&1 && break
	[ "$try" -lt 3 ] || { echo "apk add e2fsprogs e2fsprogs-extra failed 3 times:" >&2; cat /tmp/apk.log >&2; exit 1; }
	sleep 5
done
mke2fs -V 2>&1 | grep -q "^mke2fs 1.47.2 " || { echo "unexpected e2fsprogs: $(mke2fs -V 2>&1 | head -1)" >&2; exit 1; }
mkdir /w && cd /w && tar xf -
check() {
	meta=$(debugfs -R "stat $1" alice.img 2>&1)
	if ! printf "%s\n" "$meta" | grep -Eq "Type: +$2 +Mode: +$3([[:space:]]|$)" ||
	   ! printf "%s\n" "$meta" | grep -Eq "User: +$4 +Group: +$5([[:space:]]|$)"; then
		echo "unexpected metadata for $1 (want $2 $3 uid $4 gid $5):" >&2
		printf "%s\n" "$meta" >&2
		exit 1
	fi
}
check /alice/made/f.txt regular 0644 70000 80000
check /alice/made directory 0755 70000 80000
check /bob/made directory 0755 70001 80001
check /bob/made/f.txt regular 0644 70001 80001
check /alice/made-linux directory 0750 70000 80000
check /alice/made-linux/zero-dir directory 0000 70000 80000
check /alice/made-linux/zero-file regular 0000 70000 80000
check /alice/made-linux/link symlink 0777 70000 80000
check /alice/made-linux/renamed regular 0640 70000 80000
printf "%s\n" "$meta" | grep -Eq "Links: +2([[:space:]]|$)"
renamed=$(printf "%s\n" "$meta" | awk "/^Inode:/ {print \$2}")
check /alice/made-linux/hard regular 0640 70000 80000
[ -n "$renamed" ] && [ "$renamed" = "$(printf "%s\n" "$meta" | awk "/^Inode:/ {print \$2}")" ] || exit 1
check /alice/sg directory "0?2775" 0 80002
check /alice/sg/sub directory "0?2755" 70000 80002
check /alice/sg/f regular 0644 70000 80002
check /alice/sg/link symlink 0777 70000 80002
for path in /alice/intruder /bob/intruder; do
	absent=$(debugfs -R "stat $path" alice.img 2>&1)
	if ! printf "%s\n" "$absent" | grep -q "File not found by ext2_lookup"; then
		echo "could not confirm absence of $path:" >&2
		printf "%s\n" "$absent" >&2
		exit 1
	fi
done
# The extracted image must be clean without repair; a repair-required status fails.
if ! e2fsck -fn alice.img >/tmp/fsck.log 2>&1; then
	echo "e2fsck -fn failed on the extracted image:" >&2; cat /tmp/fsck.log >&2; exit 1
fi
if grep -qv -e "^e2fsck " -e "^Pass [1-5]" -e ": [0-9]*/[0-9]* files" /tmp/fsck.log; then
	echo "e2fsck -fn reported problems on the extracted image:" >&2; cat /tmp/fsck.log >&2; exit 1
fi
printf "identity-session debugfs: native and Linux creation metadata, hard links and denied write checked; e2fsck -fn clean\n"
'