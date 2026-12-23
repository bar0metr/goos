#!/bin/sh
# Runs inside the pinned Alpine container (see check-xattr.sh). Verifies the
# mixed.img and shared.img extracted after the GoOS ext4-xattr VM gate with
# pinned e2fsprogs 1.47.2: e2fsck -fn clean, debugfs ea_list/ea_get -r/stat,
# raw xattr block header words, contents and free counts.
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
mixed=/w/mixed.img
shared=/w/shared.img
original=/w/shared-original.img
[ -f "$mixed" ] && [ -f "$shared" ] && [ -f "$original" ] || {
	echo "check-xattr: input images missing" >&2
	exit 1
}
fail() {
	echo "check-xattr: $*" >&2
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

ea_list_has() { # image path name
	ea_list "$1" "$2"
	grep -qF -- "$3 (" /tmp/ea.list || {
		echo "ea_list $2:" >&2
		cat /tmp/ea.list >&2
		fail "$2 lacks attribute $3"
	}
}

ea_list_lacks() { # image path name
	ea_list "$1" "$2"
	if grep -qF -- "$3 (" /tmp/ea.list; then
		echo "ea_list $2:" >&2
		cat /tmp/ea.list >&2
		fail "$2 still has attribute $3"
	fi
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

expect_content() { # image path text
	got=$(debugfs -R "cat $2" "$1" 2>/dev/null)
	[ "$got" = "$3" ] || fail "$2 content is \"$got\", want \"$3\""
}

expect_symlink() { # image path
	debugfs -R "stat $2" "$1" 2>/dev/null | grep -q "Type: symlink" ||
		fail "$2 is not a symlink"
}

clean "$mixed" /tmp/mixed.fsck
clean "$shared" /tmp/shared.fsck

# xattr-mixed: the guest's native CLI and Linux probe mutated the fixture.
# /mixed originally held user.inline, user.empty, user.binary, user.large,
# trusted.trusted1, security.goostest, system.goostest,
# system.posix_acl_access and gnu.unknown (index 10). The guest removed
# user.empty, created/replaced user.created, set user.hex to 00ff10 and
# added trusted.added. Every other entry, including the unknown valid
# gnu.unknown, must be byte-exact.
for spec in \
	"/mixed:user.inline" "/mixed:user.binary" "/mixed:user.large" \
	"/mixed:trusted.trusted1" "/mixed:trusted.added" \
	"/mixed:security.goostest" "/mixed:system.goostest" \
	"/mixed:system.posix_acl_access" "/mixed:gnu.unknown" \
	"/mixed:user.created" "/mixed:user.hex" \
	"/external:user.small" "/dir:user.dir" "/dir:user.added" \
	"/symlink-target:user.target"; do
	path=${spec%%:*}
	name=${spec#*:}
	ea_list_has "$mixed" "$path" "$name"
done
ea_list_lacks "$mixed" /mixed user.empty
ea_list_lacks "$mixed" /external user.external
ea_list_lacks "$mixed" /plain user.a
ea_list_lacks "$mixed" /sym user.target

expect_hex "$mixed" /mixed user.inline "$(hex_of alpha)"
expect_hex "$mixed" /mixed user.binary 0001027f80feff10203040
expect_hash "$mixed" /mixed user.large "$(hash_pattern L 600)"
expect_hex "$mixed" /mixed trusted.trusted1 "$(hex_of trusted-value)"
expect_hex "$mixed" /mixed trusted.added "$(hex_of trustedv)"
expect_hex "$mixed" /mixed security.goostest "$(hex_of security-value)"
expect_hex "$mixed" /mixed system.goostest "$(hex_of system-value)"
expect_hex "$mixed" /mixed system.posix_acl_access 01000000010006000400040020000400
expect_hex "$mixed" /mixed gnu.unknown "$(hex_of unknown-valid)"
expect_hex "$mixed" /mixed user.created "$(hex_of replaced)"
expect_hex "$mixed" /mixed user.hex 00ff10
expect_hex "$mixed" /external user.small "$(hex_of s)"
expect_hex "$mixed" /dir user.dir "$(hex_of dir-value)"
expect_hex "$mixed" /dir user.added "$(hex_of added)"
expect_hex "$mixed" /symlink-target user.target "$(hex_of target-value)"

block=$(file_acl "$mixed" /mixed)
[ -n "$block" ] && [ "$block" -gt 0 ] || fail "/mixed has no xattr block after mutation"
set -- $(block_header "$mixed" "$block")
[ "${1:-}" = "ea020000" ] || fail "/mixed xattr block magic ${1:-missing}"
[ "${2:-}" = "00000001" ] || fail "/mixed xattr block refcount ${2:-missing}, want 1"
[ "${3:-}" = "00000001" ] || fail "/mixed xattr block count ${3:-missing}, want 1"
[ "$(file_acl "$mixed" /external)" = 0 ] || fail "/external still has an xattr block after its only attribute was removed"
[ "$(file_acl "$mixed" /dir)" = 0 ] || fail "/dir unexpectedly has an xattr block"
[ "$(file_acl "$mixed" /plain)" = 0 ] || fail "/plain unexpectedly has an xattr block"
[ "$(file_acl "$mixed" /symlink-target)" = 0 ] || fail "/symlink-target unexpectedly has an xattr block"
expect_content "$mixed" /mixed mixed
expect_content "$mixed" /external external
expect_content "$mixed" /symlink-target target
expect_symlink "$mixed" /sym

# The Linux abi-probe xattr run leaves /xattr-linux/xa-kept with its own
# deterministic attributes and xa-link pointing at it.
for name in user.keep user.empty user.binary user.large user.link; do
	ea_list_has "$mixed" /xattr-linux/xa-kept "$name"
done
expect_hex "$mixed" /xattr-linux/xa-kept user.keep "$(hex_of kept-inline)"
expect_empty "$mixed" /xattr-linux/xa-kept user.empty
expect_hex "$mixed" /xattr-linux/xa-kept user.binary 0001027f80feff10203040
expect_hash "$mixed" /xattr-linux/xa-kept user.large "$(hash_pattern L 600)"
expect_hex "$mixed" /xattr-linux/xa-kept user.link "$(hex_of follow-target)"
expect_content "$mixed" /xattr-linux/xa-kept kept
expect_symlink "$mixed" /xattr-linux/xa-link
kept_block=$(file_acl "$mixed" /xattr-linux/xa-kept)
[ -n "$kept_block" ] && [ "$kept_block" -gt 0 ] || fail "xa-kept has no xattr block"
set -- $(block_header "$mixed" "$kept_block")
[ "${1:-}" = "ea020000" ] || fail "xa-kept xattr block magic ${1:-missing}"
[ "${2:-}" = "00000001" ] || fail "xa-kept xattr block refcount ${2:-missing}, want 1"
[ "${3:-}" = "00000001" ] || fail "xa-kept xattr block count ${3:-missing}, want 1"
eaxa=$(file_acl "$mixed" /xattr-linux/xa-link)
[ "$eaxa" = 0 ] || fail "xa-link unexpectedly has an xattr block"

# xattr-shared: the guest COWed share-a, then removed every attribute from
# both files. No attribute or xattr block may remain, contents are intact,
# and the single shared xattr block that the original Linux-created fixture
# held is now free: free blocks are the original count plus one, free inodes
# are unchanged.
[ "$(file_acl "$shared" /share-a)" = 0 ] || fail "/share-a still has an xattr block"
[ "$(file_acl "$shared" /share-b)" = 0 ] || fail "/share-b still has an xattr block"
[ "$(file_acl "$shared" /plain)" = 0 ] || fail "/plain unexpectedly has an xattr block"
ea_list_lacks "$shared" /share-a user.shared
ea_list_lacks "$shared" /share-a user.shared2
ea_list_lacks "$shared" /share-a user.extra
ea_list_lacks "$shared" /share-b user.shared
ea_list_lacks "$shared" /share-b user.shared2
expect_content "$shared" /share-a shared-a
expect_content "$shared" /share-b shared-b
expect_content "$shared" /plain plain
orig_free=$(dumpe2fs -h "$original" 2>/dev/null | sed -n 's/^Free blocks: *//p')
new_free=$(dumpe2fs -h "$shared" 2>/dev/null | sed -n 's/^Free blocks: *//p')
[ -n "$orig_free" ] && [ -n "$new_free" ] && [ "$new_free" = "$((orig_free + 1))" ] ||
	fail "shared free blocks $new_free, original fixture had $orig_free (want one more after freeing the shared block)"
orig_inodes=$(dumpe2fs -h "$original" 2>/dev/null | sed -n 's/^Free inodes: *//p')
new_inodes=$(dumpe2fs -h "$shared" 2>/dev/null | sed -n 's/^Free inodes: *//p')
[ -n "$orig_inodes" ] && [ "$orig_inodes" = "$new_inodes" ] ||
	fail "shared free inodes $new_inodes, original fixture had $orig_inodes"

echo "xattr checker: e2fsck clean; mixed attributes, unknown entry and values verified; Linux-shared block COW and final free accounting verified"
