#!/bin/sh
# Runs inside the pinned Alpine container (see make-xattr-fixtures.sh).
# Checks the two raw images produced by the e2fsprogs and Linux 6.12 stages
# with pinned e2fsprogs 1.47.2, writes their reports and gzips them.
# Standard output is a tar; diagnostics go to standard error only.
set -eu
for try in 1 2 3; do
	apk add -q e2fsprogs e2fsprogs-extra >/tmp/apk.log 2>&1 && break
	[ "$try" -lt 3 ] || {
		echo "apk add e2fsprogs e2fsprogs-extra failed 3 times:" >&2
		cat /tmp/apk.log >&2
		exit 1
	}
	sleep 5
done
mke2fs -V 2>&1 | grep -q "^mke2fs 1.47.2 " || {
	echo "unexpected e2fsprogs: $(mke2fs -V 2>&1 | head -1)" >&2
	exit 1
}
out=/out
mkdir -p "$out"
mixed=/w/xattr-mixed.img
shared=/w/shared-after.img
[ -f "$mixed" ] && [ -f "$shared" ] || {
	echo "xattr-verify: raw images missing in /w" >&2
	exit 1
}
fail() {
	echo "xattr-verify: $*" >&2
	exit 1
}

clean() {
	if ! e2fsck -fn "$1" >"$2" 2>&1 ||
		grep -qv -e "^e2fsck " -e "^Pass [1-5]:" -e ": [0-9]*/[0-9]* files" "$2"; then
		echo "e2fsck -fn reported problems in $1:" >&2
		cat "$2" >&2
		fail "e2fsck $1"
	fi
}

file_acl() {
	value=$(debugfs -R "stat $2" "$1" 2>/dev/null |
		sed -n 's/.*File ACL: *\([0-9][0-9]*\).*/\1/p' | head -n 1)
	echo "${value:-0}"
}

# block_header prints the first five little-endian words of an xattr block:
# magic, refcount, blocks, hash, checksum.
block_header() {
	dd if="$1" bs=4096 skip="$2" count=1 2>/dev/null |
		od -An -tx4 -N20 | tr 'A-F' 'a-f' | tr -s ' \n' ' ' | sed 's/^ //;s/ $//'
}

ea_list_has() { # image path name
	debugfs -R "ea_list $2" "$1" >/tmp/ea.list 2>/tmp/ea.err ||
		fail "ea_list $2 failed"
	grep -qi "while listing\|error" /tmp/ea.err && {
		cat /tmp/ea.err >&2
		fail "ea_list $2 reported an error"
	}
	grep -qF -- "$3 (" /tmp/ea.list || {
		echo "ea_list $2:" >&2
		cat /tmp/ea.list >&2
		fail "$2 lacks attribute $3"
	}
}

ea_get_raw() { # image path attr outfile
	rm -f "$4"
	debugfs -R "ea_get -f $4 -r $2 $3" "$1" >/tmp/ea.out 2>/tmp/ea.err ||
		fail "ea_get $2 $3 failed"
	if grep -qi "while getting\|not found\|error" /tmp/ea.err; then
		cat /tmp/ea.err >&2
		fail "ea_get $2 $3 reported an error"
	fi
	[ -f "$4" ] || fail "ea_get $2 $3 wrote no output"
}

hex_of() {
	printf '%s' "$1" | od -An -tx1 -v | tr -d ' \n'
}

hash_pattern() { # char count
	printf "$1%.0s" $(seq 1 "$2") | sha256sum | cut -d' ' -f1
}

expect_hex() { # image path attr hex
	ea_get_raw "$1" "$2" "$3" /tmp/value
	got=$(od -An -tx1 -v /tmp/value | tr -d ' \n')
	[ "$got" = "$4" ] || fail "$2 $3 raw value $got, want $4"
}

expect_hash() { # image path attr sha256
	ea_get_raw "$1" "$2" "$3" /tmp/value
	got=$(sha256sum /tmp/value | cut -d' ' -f1)
	[ "$got" = "$4" ] || fail "$2 $3 sha256 $got, want $4"
}

expect_empty() { # image path attr
	ea_get_raw "$1" "$2" "$3" /tmp/value
	[ ! -s /tmp/value ] || fail "$2 $3 is not empty"
}

clean "$mixed" "$out/xattr-mixed.fsck"
clean "$shared" "$out/xattr-shared.fsck"

# xattr-mixed: inline user.inline and user.empty, external block with the
# rest; gnu.unknown is prefix index 10 (unknown to GoOS, valid on disk).
block=$(file_acl "$mixed" /mixed)
[ -n "$block" ] && [ "$block" -gt 0 ] || fail "/mixed has no external xattr block"
echo "mixed_file_acl=$block" >"$out/xattr-mixed.header"
echo "mixed_header=$(block_header "$mixed" "$block")" >>"$out/xattr-mixed.header"
set -- $(cat "$out/xattr-mixed.header" | sed -n 's/^mixed_header=//p')
[ "${1:-}" = "ea020000" ] || fail "/mixed xattr block magic ${1:-missing}"
[ "${2:-}" = "00000001" ] || fail "/mixed xattr block refcount ${2:-missing}, want 1"
[ "${3:-}" = "00000001" ] || fail "/mixed xattr block count ${3:-missing}, want 1"

for spec in \
	"/mixed:user.inline" "/mixed:user.empty" "/mixed:user.binary" "/mixed:user.large" \
	"/mixed:trusted.trusted1" "/mixed:security.goostest" "/mixed:system.goostest" \
	"/mixed:system.posix_acl_access" "/mixed:gnu.unknown" \
	"/external:user.external" "/dir:user.dir" "/symlink-target:user.target"; do
	path=${spec%%:*}
	name=${spec#*:}
	ea_list_has "$mixed" "$path" "$name"
done
expect_hex "$mixed" /mixed user.inline "$(hex_of alpha)"
expect_empty "$mixed" /mixed user.empty
expect_hex "$mixed" /mixed user.binary 0001027f80feff10203040
expect_hash "$mixed" /mixed user.large "$(hash_pattern L 600)"
expect_hex "$mixed" /mixed trusted.trusted1 "$(hex_of trusted-value)"
expect_hex "$mixed" /mixed security.goostest "$(hex_of security-value)"
expect_hex "$mixed" /mixed system.goostest "$(hex_of system-value)"
expect_hex "$mixed" /mixed system.posix_acl_access 01000000010006000400040020000400
expect_hex "$mixed" /mixed gnu.unknown "$(hex_of unknown-valid)"
expect_hash "$mixed" /external user.external "$(hash_pattern E 700)"
expect_hex "$mixed" /dir user.dir "$(hex_of dir-value)"
expect_hex "$mixed" /symlink-target user.target "$(hex_of target-value)"
[ "$(file_acl "$mixed" /external)" -gt 0 ] || fail "/external lost its xattr block"
[ "$(file_acl "$mixed" /dir)" = 0 ] || fail "/dir unexpectedly has an xattr block"

# xattr-shared: the Linux 6.12 guest wrote identical attributes to two
# inodes; they must share one physical block with refcount 2.
blocka=$(file_acl "$shared" /share-a)
blockb=$(file_acl "$shared" /share-b)
[ -n "$blocka" ] && [ "$blocka" -gt 0 ] || fail "/share-a has no xattr block"
[ "$blocka" = "$blockb" ] || fail "/share-a block $blocka and /share-b block $blockb differ"
echo "shared_file_acl=$blocka" >"$out/xattr-shared.header"
echo "shared_header=$(block_header "$shared" "$blocka")" >>"$out/xattr-shared.header"
set -- $(sed -n 's/^shared_header=//p' "$out/xattr-shared.header")
[ "${1:-}" = "ea020000" ] || fail "/share-a xattr block magic ${1:-missing}"
[ "${2:-}" = "00000002" ] || fail "/share-a xattr block refcount ${2:-missing}, want 2"
[ "${3:-}" = "00000001" ] || fail "/share-a xattr block count ${3:-missing}, want 1"
for path in /share-a /share-b; do
	ea_list_has "$shared" "$path" user.shared
	ea_list_has "$shared" "$path" user.shared2
	expect_hash "$shared" "$path" user.shared "$(hash_pattern S 700)"
	expect_hex "$shared" "$path" user.shared2 "$(hex_of shared-two)"
done
[ "$(file_acl "$shared" /plain)" = 0 ] || fail "/plain unexpectedly has an xattr block"

dumpe2fs -h "$mixed" >"$out/xattr-mixed.dumpe2fs" 2>/dev/null
dumpe2fs -h "$shared" >"$out/xattr-shared.dumpe2fs" 2>/dev/null
{
	debugfs -R "stat /mixed" "$mixed" 2>/dev/null
	debugfs -R "stat /external" "$mixed" 2>/dev/null
	debugfs -R "stat /dir" "$mixed" 2>/dev/null
	debugfs -R "stat /symlink-target" "$mixed" 2>/dev/null
} >"$out/xattr-mixed.stat"
{
	debugfs -R "ea_list /mixed" "$mixed" 2>/dev/null
	debugfs -R "ea_list /external" "$mixed" 2>/dev/null
	debugfs -R "ea_list /dir" "$mixed" 2>/dev/null
	debugfs -R "ea_list /symlink-target" "$mixed" 2>/dev/null
} >"$out/xattr-mixed.ea-list"
{
	debugfs -R "ea_list /share-a" "$shared" 2>/dev/null
	debugfs -R "ea_list /share-b" "$shared" 2>/dev/null
} >"$out/xattr-shared.ea-list"
{
	debugfs -R "stat /share-a" "$shared" 2>/dev/null
	debugfs -R "stat /share-b" "$shared" 2>/dev/null
} >"$out/xattr-shared.stat"

gzip -9n -c "$mixed" >"$out/xattr-mixed.img.gz"
gzip -9n -c "$shared" >"$out/xattr-shared.img.gz"
[ -f /w/linux-share.log ] && cp /w/linux-share.log "$out/linux-share.log"
tar -C "$out" -cf - .
