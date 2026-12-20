#!/bin/sh
# Runs inside the pinned Alpine container (see check-xattr-roundtrip.sh).
# Independent debugfs/e2fsck checks of each clean handoff of the real-Linux
# xattr round trip.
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
phase=$(cat /w/phase)
mixed=/w/mixed.img
shared=/w/shared.img
fail() {
	echo "check-xattr-roundtrip ($phase): $*" >&2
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
block_header() {
	dd if="$1" bs=4096 skip="$2" count=1 2>/dev/null |
		od -An -tx4 -N20 | tr 'A-F' 'a-f' | tr -s ' \n' ' ' | sed 's/^ //;s/ $//'
}
ea_list() {
	debugfs -R "ea_list $2" "$1" >/tmp/ea.list 2>/tmp/ea.err ||
		fail "ea_list $2 failed"
	if grep -qi "while listing\|error" /tmp/ea.err; then
		cat /tmp/ea.err >&2
		fail "ea_list $2 reported an error"
	fi
}
ea_list_has() {
	ea_list "$1" "$2"
	grep -qF -- "$3 (" /tmp/ea.list || fail "$2 lacks attribute $3"
}
ea_list_lacks() {
	ea_list "$1" "$2"
	if grep -qF -- "$3 (" /tmp/ea.list; then
		fail "$2 still has attribute $3"
	fi
}
ea_get_raw() {
	rm -f "$4"
	debugfs -R "ea_get -f $4 -r $2 $3" "$1" >/tmp/ea.out 2>/tmp/ea.err ||
		fail "ea_get $2 $3 failed"
	if grep -qi "while getting\|not found\|error" /tmp/ea.err; then
		cat /tmp/ea.err >&2
		fail "ea_get $2 $3 reported an error"
	fi
	[ -f "$4" ] || fail "ea_get $2 $3 wrote no output"
}
hex_of() { printf '%s' "$1" | od -An -tx1 -v | tr -d ' \n'; }
hash_pattern() { printf "$1%.0s" $(seq 1 "$2") | sha256sum | cut -d' ' -f1; }
expect_hex() {
	ea_get_raw "$1" "$2" "$3" /tmp/value
	got=$(od -An -tx1 -v /tmp/value | tr -d ' \n')
	[ "$got" = "$4" ] || fail "$2 $3 raw $got, want $4"
}
expect_hash() {
	ea_get_raw "$1" "$2" "$3" /tmp/value
	got=$(sha256sum /tmp/value | cut -d' ' -f1)
	[ "$got" = "$4" ] || fail "$2 $3 sha256 $got, want $4"
}
expect_content() {
	got=$(debugfs -R "cat $2" "$1" 2>/dev/null)
	[ "$got" = "$3" ] || fail "$2 content is \"$got\", want \"$3\""
}
expect_symlink() {
	debugfs -R "stat $2" "$1" 2>/dev/null | grep -q "Type: symlink" ||
		fail "$2 is not a symlink"
}

clean "$mixed" /tmp/mixed.fsck
clean "$shared" /tmp/shared.fsck

# Mixed: GoOS state after Linux modified it (both phases), plus the second
# GoOS mutation in the final phase.
for spec in \
	"/mixed:user.inline" "/mixed:user.binary" "/mixed:user.large" \
	"/mixed:trusted.trusted1" "/mixed:trusted.added" \
	"/mixed:security.goostest" "/mixed:system.goostest" \
	"/mixed:system.posix_acl_access" "/mixed:gnu.unknown" \
	"/mixed:user.linux" "/mixed:user.created" \
	"/external:user.small" "/dir:user.dir" "/dir:user.added" \
	"/symlink-target:user.target"; do
	ea_list_has "$mixed" "${spec%%:*}" "${spec#*:}"
done
ea_list_lacks "$mixed" /mixed user.hex
ea_list_lacks "$mixed" /mixed user.empty
ea_list_lacks "$mixed" /plain user.a
expect_hex "$mixed" /mixed user.inline "$(hex_of alpha)"
expect_hex "$mixed" /mixed user.binary 0001027f80feff10203040
expect_hash "$mixed" /mixed user.large "$(hash_pattern L 600)"
expect_hex "$mixed" /mixed trusted.trusted1 "$(hex_of trusted-value)"
expect_hex "$mixed" /mixed trusted.added "$(hex_of trustedv)"
expect_hex "$mixed" /mixed security.goostest "$(hex_of security-value)"
expect_hex "$mixed" /mixed system.goostest "$(hex_of system-value)"
expect_hex "$mixed" /mixed system.posix_acl_access 01000000010006000400040020000400
expect_hex "$mixed" /mixed gnu.unknown "$(hex_of unknown-valid)"
expect_hex "$mixed" /mixed user.linux "$(hex_of linux-created)"
expect_hex "$mixed" /mixed user.created "$(hex_of linux-replaced)"
expect_hex "$mixed" /external user.small "$(hex_of s)"
expect_hex "$mixed" /dir user.dir "$(hex_of dir-value)"
expect_hex "$mixed" /dir user.added "$(hex_of added)"
expect_hex "$mixed" /symlink-target user.target "$(hex_of target-value)"
expect_content "$mixed" /mixed mixed
expect_content "$mixed" /external external
expect_content "$mixed" /symlink-target target
expect_symlink "$mixed" /sym
if [ "$phase" = "goos2" ]; then
	ea_list_has "$mixed" /mixed user.goos2
	expect_hex "$mixed" /mixed user.goos2 "$(hex_of goos2)"
fi
block=$(file_acl "$mixed" /mixed)
[ -n "$block" ] && [ "$block" -gt 0 ] || fail "/mixed has no xattr block"
set -- $(block_header "$mixed" "$block")
[ "${1:-}" = "ea020000" ] && [ "${2:-}" = "00000001" ] && [ "${3:-}" = "00000001" ] ||
	fail "/mixed block header $(block_header "$mixed" "$block")"
[ "$(file_acl "$mixed" /external)" = 0 ] || fail "/external unexpectedly has a block"
[ "$(file_acl "$mixed" /dir)" = 0 ] || fail "/dir unexpectedly has a block"
[ "$(file_acl "$mixed" /plain)" = 0 ] || fail "/plain unexpectedly has a block"
# The probe files left by GoOS boot 1 remain.
for name in user.keep user.empty user.binary user.large user.link; do
	ea_list_has "$mixed" /xattr-linux/xa-kept "$name"
done
expect_hex "$mixed" /xattr-linux/xa-kept user.keep "$(hex_of kept-inline)"
expect_hash "$mixed" /xattr-linux/xa-kept user.large "$(hash_pattern L 600)"
expect_content "$mixed" /xattr-linux/xa-kept kept
expect_symlink "$mixed" /xattr-linux/xa-link

if [ "$phase" = "linux" ]; then
	# Linux recreated identical user.* attributes on both share files; its
	# kernel shares one xattr block again (refcount 2).
	blocka=$(file_acl "$shared" /share-a)
	blockb=$(file_acl "$shared" /share-b)
	[ -n "$blocka" ] && [ "$blocka" -gt 0 ] && [ "$blocka" = "$blockb" ] ||
		fail "Linux did not share the block: share-a $blocka share-b $blockb"
	set -- $(block_header "$shared" "$blocka")
	[ "${1:-}" = "ea020000" ] && [ "${2:-}" = "00000002" ] && [ "${3:-}" = "00000001" ] ||
		fail "Linux shared block header $(block_header "$shared" "$blocka")"
	for path in /share-a /share-b; do
		ea_list_has "$shared" "$path" user.shared
		ea_list_has "$shared" "$path" user.shared2
		expect_hash "$shared" "$path" user.shared "$(hash_pattern S 700)"
		expect_hex "$shared" "$path" user.shared2 "$(hex_of shared-two)"
	done
	[ "$(file_acl "$shared" /plain)" = 0 ] || fail "/plain unexpectedly has a block"
	expect_content "$shared" /share-a shared-a
	expect_content "$shared" /share-b shared-b
	expect_content "$shared" /plain plain
	echo "roundtrip linux checker: e2fsck clean; Linux-created shared block refcount 2 and GoOS/Linux values verified"
else
	# GoOS COWed share-a away from the Linux-created shared block.
	blocka=$(file_acl "$shared" /share-a)
	blockb=$(file_acl "$shared" /share-b)
	[ -n "$blocka" ] && [ "$blocka" -gt 0 ] && [ -n "$blockb" ] && [ "$blockb" -gt 0 ] && [ "$blocka" != "$blockb" ] ||
		fail "GoOS COW did not split blocks: share-a $blocka share-b $blockb"
	for path in /share-a /share-b; do
		ea_list_has "$shared" "$path" user.shared
		ea_list_has "$shared" "$path" user.shared2
		expect_hash "$shared" "$path" user.shared "$(hash_pattern S 700)"
		expect_hex "$shared" "$path" user.shared2 "$(hex_of shared-two)"
	done
	ea_list_has "$shared" /share-a user.extra
	expect_hex "$shared" /share-a user.extra "$(hex_of cow-extra-0123456789abcdefghij)"
	ea_list_lacks "$shared" /share-b user.extra
	set -- $(block_header "$shared" "$blocka")
	[ "${1:-}" = "ea020000" ] && [ "${2:-}" = "00000001" ] && [ "${3:-}" = "00000001" ] ||
		fail "share-a private block header $(block_header "$shared" "$blocka")"
	set -- $(block_header "$shared" "$blockb")
	[ "${1:-}" = "ea020000" ] && [ "${2:-}" = "00000001" ] && [ "${3:-}" = "00000001" ] ||
		fail "share-b old block header $(block_header "$shared" "$blockb")"
	expect_content "$shared" /share-a shared-a
	expect_content "$shared" /share-b shared-b
	expect_content "$shared" /plain plain
	echo "roundtrip goos2 checker: e2fsck clean; GoOS COW split, peer, values and second mutation verified"
fi
