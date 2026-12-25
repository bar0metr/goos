#!/bin/sh
# M8b corrective B09: prove actual first-use transitions on the saved handoff
# images under build/ext4-uninit-roundtrip (base -> linux1 -> goos1 -> linux2
# -> goos2 -> dirty -> recover) for both uninit-32 and uninit-wide.
#
# The script never modifies the saved images. It verifies their provenance
# hashes against the recorded stage logs (linux{1,2}/images.sha256,
# dirty/raw.sha256, the roundtrip sha256sums list, and the pinned testdata
# for base), records derived-copy equality (dirty-run/recover-in), then
# inside pinned Alpine/e2fsprogs 1.47.2:
#   * prints the raw group descriptors (flags, freeBlocks, freeInodes,
#     usedDirs, itableUnused) of every stage and checks superblock sums and
#     monotonic allocation counts;
#   * requires the frozen expected lazy-flag transitions and their exact new
#     inode/block placement per cleared group (bitmap diff between adjacent
#     stages, inode type via debugfs stat, block owner via debugfs icheck,
#     logical-block-0 placement via debugfs bmap);
#   * runs e2fsck -fn on every clean stage (base, linux1, goos1, linux2,
#     goos2, recover) and requires a clean report, which rules out duplicate
#     or inconsistent allocation; the raw dirty cut is explicitly recorded
#     as needing recovery and its clean replay is proven by the roundtrip
#     checker, not inferred here;
#   * records missing evidence honestly: a missing roundtrip stage image or
#     recorded provenance hash is a hard failure naming the missing path.
# Optional supplementary stage images (build/ext4-uninit/{uninit-32,
# uninit-wide,uninit-control}.img) are recorded with hashes when present but
# are not part of this proof.
#
# usage: check-uninit-handoff-transitions.sh [ROUNDTRIP_DIR]
set -eu
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
if [ $# -gt 1 ]; then
	echo "usage: check-uninit-handoff-transitions.sh [ROUNDTRIP_DIR]" >&2
	exit 2
fi
rt=${1:-$repo/build/ext4-uninit-roundtrip}
[ -d "$rt" ] || {
	echo "check-uninit-handoff-transitions: missing evidence: roundtrip directory $rt" >&2
	exit 1
}
command -v docker >/dev/null || {
	echo "check-uninit-handoff-transitions: docker not found; this gate cannot be skipped" >&2
	exit 1
}
command -v gzip >/dev/null || {
	echo "check-uninit-handoff-transitions: gzip not found" >&2
	exit 1
}
command -v tar >/dev/null || {
	echo "check-uninit-handoff-transitions: tar not found" >&2
	exit 1
}
IMAGE=alpine@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8
prov=$(mktemp -d "${TMPDIR:-/tmp}/goos-uninit-handoff-prov.XXXXXX")
trap 'rm -rf "$prov"' EXIT
hash_file() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | awk '{print $1}'
	else
		shasum -a 256 "$1" | awk '{print $1}'
	fi
}
hash_gzip_stream() {
	if command -v sha256sum >/dev/null 2>&1; then
		gzip -dc "$1" | sha256sum | awk '{print $1}'
	else
		gzip -dc "$1" | shasum -a 256 | awk '{print $1}'
	fi
}
lookup_root() { # stage width
	[ -f "$rt/sha256sums" ] || return 1
	awk -v f="uninit-$2.img" -v s="/$1/" 'index($0, s) > 0 { n = split($2, a, "/"); if (a[n] == f) { print $1; exit } }' "$rt/sha256sums"
}
lookup_tag() { # file image
	[ -f "$1" ] || return 1
	awk -v f="$2" '$1 == f { for (i = 1; i <= NF; i++) if ($i == "sha256:") { print $(i + 1); exit } }' "$1"
}
lookup_sha() { # file image
	[ -f "$1" ] || return 1
	awk -v f="$2" '{ n = split($2, a, "/"); if (a[n] == f) { print $1; exit } }' "$1"
}
prov_fail() {
	echo "check-uninit-handoff-transitions: provenance missing or mismatched: $*" >&2
	exit 1
}

: >"$prov/actual.sha256"
echo "check-uninit-handoff-transitions: stage provenance (roundtrip directory $rt)"
for w in 32 wide; do
	for stage in base linux1 goos1 linux2 goos2 dirty recover; do
		img="$rt/$stage/uninit-$w.img"
		[ -s "$img" ] || {
			echo "check-uninit-handoff-transitions: missing evidence: $stage/uninit-$w.img" >&2
			exit 1
		}
		actual=$(hash_file "$img")
		printf '%s  %s/%s\n' "$actual" "$w" "$stage" >>"$prov/actual.sha256"
		case "$stage" in
		base)
			gz="$repo/userspace/ext4/testdata/uninit-$w.img.gz"
			[ -s "$gz" ] || {
				echo "check-uninit-handoff-transitions: missing provenance evidence: $gz" >&2
				exit 1
			}
			rec=$(hash_gzip_stream "$gz")
			[ "$actual" = "$rec" ] || prov_fail "base/uninit-$w.img sha256=$actual != gzip -dc testdata/uninit-$w.img.gz sha256=$rec"
			echo "  uninit-$w base: sha256=$actual verified against pinned testdata/uninit-$w.img.gz"
			;;
		linux1 | linux2)
			tagfile="$rt/$stage/images.sha256"
			[ -f "$tagfile" ] || {
				echo "check-uninit-handoff-transitions: missing provenance evidence: $stage/images.sha256" >&2
				exit 1
			}
			rec=$(lookup_tag "$tagfile" "uninit-$w.img" || true)
			[ -n "$rec" ] || prov_fail "no recorded hash in $stage/images.sha256 for uninit-$w.img"
			[ "$actual" = "$rec" ] || prov_fail "$stage/uninit-$w.img sha256=$actual != images.sha256 $rec"
			rec2=$(lookup_root "$stage" "$w" || true)
			[ -n "$rec2" ] || prov_fail "no recorded hash in $rt/sha256sums for $stage/uninit-$w.img"
			[ "$actual" = "$rec2" ] || prov_fail "$stage/uninit-$w.img sha256=$actual != sha256sums $rec2"
			echo "  uninit-$w $stage: sha256=$actual verified against images.sha256 and sha256sums"
			;;
		goos1 | goos2 | recover)
			rec=$(lookup_root "$stage" "$w" || true)
			[ -n "$rec" ] || prov_fail "no recorded hash in $rt/sha256sums for $stage/uninit-$w.img"
			[ "$actual" = "$rec" ] || prov_fail "$stage/uninit-$w.img sha256=$actual != sha256sums $rec"
			echo "  uninit-$w $stage: sha256=$actual verified against roundtrip sha256sums"
			;;
		dirty)
			[ -f "$rt/dirty/raw.sha256" ] || {
				echo "check-uninit-handoff-transitions: missing provenance evidence: dirty/raw.sha256" >&2
				exit 1
			}
			rec=$(lookup_sha "$rt/dirty/raw.sha256" "uninit-$w.img" || true)
			[ -n "$rec" ] || prov_fail "no recorded hash in dirty/raw.sha256 for uninit-$w.img"
			[ "$actual" = "$rec" ] || prov_fail "dirty/uninit-$w.img sha256=$actual != dirty/raw.sha256 $rec"
			echo "  uninit-$w dirty: sha256=$actual verified against dirty/raw.sha256"
			;;
		esac
	done
done
for w in 32 wide; do
	da=$(awk -v k="$w/dirty" '$2 == k { print $1 }' "$prov/actual.sha256")
	for extra in dirty-run recover-in; do
		img="$rt/$extra/uninit-$w.img"
		if [ -s "$img" ]; then
			ea=$(hash_file "$img")
			[ "$ea" = "$da" ] || prov_fail "$extra/uninit-$w.img sha256=$ea != recorded dirty raw copy sha256=$da"
			echo "  uninit-$w $extra: sha256=$ea equals dirty raw copy (derived-copy provenance verified)"
		else
			echo "  uninit-$w $extra: optional derived copy missing (recorded honestly; not required for the transition proof)"
		fi
	done
done
for name in uninit-32 uninit-wide uninit-control; do
	img="$repo/build/ext4-uninit/$name.img"
	if [ -s "$img" ]; then
		echo "  supplementary evidence (not part of this transition proof): build/ext4-uninit/$name.img sha256=$(hash_file "$img")"
	else
		echo "  supplementary evidence missing: build/ext4-uninit/$name.img (recorded honestly; not gated here)"
	fi
done

inner=$(sed -n '/^# --- M8B HANDOFF TRANSITIONS INNER SCRIPT BEGIN ---$/,/^# --- M8B HANDOFF TRANSITIONS INNER SCRIPT END ---$/p' "$0" | sed '1d;$d')
rt_parent=$(dirname "$rt")
rt_base=$(basename "$rt")
verify_status=0
(
	tar -C "$rt_parent" -cf - "$rt_base" | gzip -c |
		docker run --rm -i ${DOCKER_FLAGS:-} --platform linux/amd64 "$IMAGE" \
			sh -c "$inner" sh "$rt_base"
) || verify_status=$?
if [ "$verify_status" -ne 0 ]; then
	echo "check-uninit-handoff-transitions: verification failed (status $verify_status)" >&2
	exit "$verify_status"
fi

while read -r want label; do
	w=${label%/*}
	stage=${label#*/}
	img="$rt/$stage/uninit-$w.img"
	got=$(hash_file "$img")
	[ "$got" = "$want" ] || {
		echo "check-uninit-handoff-transitions: saved image changed during verification: $label sha256=$got, was $want" >&2
		exit 1
	}
done <"$prov/actual.sha256"
echo "check-uninit-handoff-transitions: PASS all 14 roundtrip stage images unmodified and provenance-verified; actual first-use transitions and placement proven for uninit-32 and uninit-wide"
exit 0

# --- M8B HANDOFF TRANSITIONS INNER SCRIPT BEGIN ---
set -eu
for try in 1 2 3; do
	apk add -q e2fsprogs e2fsprogs-extra >/tmp/apk.log 2>&1 && break
	[ "$try" -lt 3 ] || {
		cat /tmp/apk.log >&2
		exit 1
	}
	sleep 5
done
mke2fs -V 2>&1 | grep -q "^mke2fs 1.47.2 " || {
	echo "unexpected e2fsprogs: $(mke2fs -V 2>&1 | head -1)" >&2
	exit 1
}
mkdir -p /w && cd /w && gzip -dc | tar xf -
RT=${1:?roundtrip directory basename required}
root="/w/$RT"
fail() {
	echo "check-uninit-handoff-transitions: $*" >&2
	exit 1
}
u16le() { dd if="$1" bs=1 skip="$2" count=2 2>/dev/null | od -An -tu2 | tr -d ' \n'; }
u32le() { dd if="$1" bs=1 skip="$2" count=4 2>/dev/null | od -An -tu4 | tr -d ' \n'; }
gfield() { dd if="$1" bs=1 skip=$((4096 + $3 * $2 + $4)) count=2 2>/dev/null | od -An -tu2 | tr -d ' \n'; }
gu32() { dd if="$1" bs=1 skip=$((4096 + $3 * $2 + $4)) count=4 2>/dev/null | od -An -tu4 | tr -d ' \n'; }
sha() { sha256sum "$1" | awk '{print $1}'; }
setbits() { # file limit-bits -> sorted 0-based set bit indexes
	od -An -tu1 -v "$1" | awk -v limit="$2" '
	{
		for (i = 1; i <= NF; i++) {
			v = $i + 0
			for (b = 0; b < 8; b++) {
				idx = n * 8 + b
				if (idx >= limit) break
				p = 1
				for (k = 0; k < b; k++) p *= 2
				if (int(v / p) % 2 == 1) print idx
			}
			n++
		}
	}'
}
clean() {
	if ! e2fsck -fn "$1" >"$1.fsck" 2>&1 ||
		grep -qv -e "^e2fsck " -e "^Pass [1-5]:" -e ": [0-9]*/[0-9]* files" "$1.fsck"; then
		echo "e2fsck -fn reported problems in $1:" >&2
		cat "$1.fsck" >&2
		fail "e2fsck -fn clean-stage check failed for $1"
	fi
}
inode_type() {
	debugfs -R "stat <$2>" "$1" 2>/dev/null < /dev/null | sed -n 's/.*Type: \([a-z]*\).*/\1/p' | head -1
}
icheck_owner() {
	debugfs -R "icheck $2" "$1" 2>/dev/null < /dev/null | awk -v b="$2" '$1 == b { print $2; exit }'
}
bmap0() {
	debugfs -R "bmap <$2> 0" "$1" 2>/dev/null < /dev/null | tail -n 1 | tr -d ' \r\n'
}
expected_cleared() {
	case "$1/$2/$3" in
	32/linux1/1) echo 1 ;;
	32/goos1/4) echo 3 ;;
	wide/linux1/4) echo 2 ;;
	wide/goos1/6) echo 3 ;;
	*) echo 0 ;;
	esac
}
expected_new_inodes() {
	case "$1/$2/$3" in
	32/linux1/1) echo "1025" ;;
	32/goos1/4) echo "4097 4098" ;;
	wide/goos1/6) echo "6145 6146" ;;
	*) echo "" ;;
	esac
}
expected_new_blocks() {
	case "$1/$2/$3" in
	32/linux1/1) echo "4608 4609" ;;
	32/goos1/4) echo "16384 16385" ;;
	wide/linux1/4) echo "16384" ;;
	wide/goos1/6) echo "24576 24577" ;;
	*) echo "" ;;
	esac
}
expected_inode_type() {
	case "$1/$2/$3" in
	32/linux1/1025) echo directory ;;
	32/goos1/4097) echo directory ;;
	32/goos1/4098) echo regular ;;
	wide/goos1/6145) echo directory ;;
	wide/goos1/6146) echo regular ;;
	*) echo UNEXPECTED ;;
	esac
}
expected_inode_bmap() {
	case "$1/$2/$3" in
	32/linux1/1025) echo 607 ;;
	32/goos1/4097) echo 16384 ;;
	32/goos1/4098) echo 16385 ;;
	wide/goos1/6145) echo 24576 ;;
	wide/goos1/6146) echo 24577 ;;
	*) echo UNEXPECTED ;;
	esac
}
expected_block_owner() {
	case "$1/$2/$3" in
	32/linux1/4608) echo 25 ;;
	32/linux1/4609) echo 26 ;;
	32/goos1/16384) echo 4097 ;;
	32/goos1/16385) echo 4098 ;;
	wide/linux1/16384) echo 25 ;;
	wide/goos1/24576) echo 6145 ;;
	wide/goos1/24577) echo 6146 ;;
	*) echo UNEXPECTED ;;
	esac
}

# Hash every saved image before any inspection; rechecked after all checks.
: >all.before
for w in 32 wide; do
	for stage in base linux1 goos1 linux2 goos2 dirty recover; do
		img="$root/$stage/uninit-$w.img"
		[ -s "$img" ] || fail "missing evidence: $stage/uninit-$w.img"
		printf '%s  %s/%s\n' "$(sha "$img")" "$w" "$stage" >>all.before
	done
done

for w in 32 wide; do
	DS=32
	[ "$w" = wide ] && DS=128
	: >seen
	: >want
	case "$w" in
	32)
		printf '%s\n' linux1:1:1 goos1:4:3 >want
		;;
	wide)
		printf '%s\n' linux1:4:2 goos1:6:3 >want
		;;
	esac
	prev=
	for stage in base linux1 goos1 linux2 goos2 dirty recover; do
		img="$root/$stage/uninit-$w.img"
		cur="$w-$stage.desc"
		: >"$cur"
		for g in 0 1 2 3 4 5 6 7; do
			fl=$(gfield "$img" "$DS" "$g" 0x12)
			fb=$(gfield "$img" "$DS" "$g" 0x0C)
			fi_=$(gfield "$img" "$DS" "$g" 0x0E)
			ud=$(gfield "$img" "$DS" "$g" 0x10)
			iu=$(gfield "$img" "$DS" "$g" 0x1C)
			echo "$g $fl $fb $fi_ $ud $iu" >>"$cur"
		done
		echo "stage uninit-$w/$stage raw group descriptors:"
		awk '{ printf "  g%s flags=%s freeBlocks=%s freeInodes=%s usedDirs=%s itableUnused=%s\n", $1, $2, $3, $4, $5, $6 }' "$cur"
		sbfb=$(u32le "$img" $((1024 + 0x0C)))
		sbfi=$(u32le "$img" $((1024 + 0x10)))
		sumfb=$(awk '{ s += $3 } END { print s }' "$cur")
		sumfi=$(awk '{ s += $4 } END { print s }' "$cur")
		[ "$sbfb" = "$sumfb" ] || fail "uninit-$w/$stage superblock freeBlocks $sbfb != descriptor sum $sumfb"
		[ "$sbfi" = "$sumfi" ] || fail "uninit-$w/$stage superblock freeInodes $sbfi != descriptor sum $sumfi"
		if [ "$stage" != dirty ]; then
			clean "$img"
			echo "  uninit-$w/$stage: e2fsck -fn clean (no duplicate or inconsistent allocation)"
		else
			[ $(( $(u32le "$img" $((1024 + 0x60))) & 0x4 )) -ne 0 ] || fail "uninit-$w/dirty: needs_recovery is clear in the raw dirty cut"
			echo "  uninit-$w/dirty: raw cut has needs_recovery set; e2fsck -fn intentionally not applied to this unclean image (clean replay is proven by the separate roundtrip checker)"
		fi
		if [ "$stage" = base ]; then
			# Pinned pre-operation lazy groups of both fixtures.
			for g in 4 6; do
				row=$(awk -v g="$g" '$1 == g { print $2, $3, $4, $5, $6 }' "$cur")
				[ "$row" = "3 4096 1024 0 1024" ] || fail "uninit-$w base group $g is '$row', want flags=3 freeBlocks=4096 freeInodes=1024 usedDirs=0 itableUnused=1024"
			done
			echo "  uninit-$w/base: pre-state lazy groups g4 and g6 are flags=3 freeBlocks=4096 freeInodes=1024 usedDirs=0 itableUnused=1024"
		fi
		if [ -n "$prev" ]; then
			pimg="$root/$prev/uninit-$w.img"
			while read -r g fl fb fi_ ud iu; do
				prow=$(awk -v g="$g" '$1 == g { print $2, $3, $4, $5, $6 }' "$w-$prev.desc")
				pfl=$(printf '%s\n' "$prow" | cut -d' ' -f1)
				pfb=$(printf '%s\n' "$prow" | cut -d' ' -f2)
				pfi=$(printf '%s\n' "$prow" | cut -d' ' -f3)
				pud=$(printf '%s\n' "$prow" | cut -d' ' -f4)
				piu=$(printf '%s\n' "$prow" | cut -d' ' -f5)
				[ "$fb" -le "$pfb" ] || fail "uninit-$w $prev->$stage g$g freeBlocks increased $pfb->$fb (allocation-only workload expected)"
				[ "$fi_" -le "$pfi" ] || fail "uninit-$w $prev->$stage g$g freeInodes increased $pfi->$fi_ (allocation-only workload expected)"
				[ "$ud" -ge "$pud" ] || fail "uninit-$w $prev->$stage g$g usedDirs decreased $pud->$ud"
				[ "$iu" -le "$piu" ] || fail "uninit-$w $prev->$stage g$g itableUnused increased $piu->$iu"
				[ $((fl & ~pfl)) -eq 0 ] || fail "uninit-$w $prev->$stage g$g lazy flags re-set: flags $pfl->$fl"
				cleared=$((pfl & ~fl))
				[ "$cleared" -eq 0 ] && continue
				want_cleared=$(expected_cleared "$w" "$stage" "$g")
				[ "$cleared" = "$want_cleared" ] || fail "uninit-$w $prev->$stage g$g cleared lazy mask $cleared, want $want_cleared (unexpected transition)"
				newinodes=""
				newblocks=""
				# Block bitmap is interpretable once BLOCK_UNINIT (0x2) is
				# clear. When the group was BLOCK_UNINIT before this stage,
				# its old bitmap is uninitialized/stale: before-set/after-clear
				# bits are not frees. Only the post-initialization bitmap is
				# meaningful, and every used bit in its valid range is a
				# post-init allocation/metadata bit. When the bitmap was
				# already initialized on both sides, diff it and check frees.
				if [ $((fl & 2)) -eq 0 ]; then
					pbb=$(gu32 "$pimg" "$DS" "$g" 0)
					cbb=$(gu32 "$img" "$DS" "$g" 0)
					dd if="$pimg" bs=4096 skip="$pbb" count=1 of="prev-bb.bin" 2>/dev/null
					dd if="$img" bs=4096 skip="$cbb" count=1 of="cur-bb.bin" 2>/dev/null
					setbits cur-bb.bin 4096 >cur-bb.bits
					if [ $((pfl & 2)) -eq 0 ]; then
						setbits prev-bb.bin 4096 >prev-bb.bits
						newblocks=$(comm -13 prev-bb.bits cur-bb.bits | awk -v s=$((g * 4096)) '{ printf "%s%d", (NR > 1 ? " " : ""), s + $1 }')
						[ -z "$(comm -23 prev-bb.bits cur-bb.bits)" ] || fail "uninit-$w $prev->$stage g$g freed blocks during a first-use transition; unexpected for the saved workload"
					else
						newblocks=$(awk -v s=$((g * 4096)) '{ printf "%s%d", (NR > 1 ? " " : ""), s + $1 }' cur-bb.bits)
					fi
				fi
				# Inode bitmap is interpretable once INODE_UNINIT (0x1) is
				# clear. A group that was INODE_UNINIT before has an
				# uninitialized/stale inode bitmap; its post-init used bits in
				# the valid range are the new inodes (no frees inferred).
				# Already-initialized sides are diffed and freed-checked.
				if [ $((fl & 1)) -eq 0 ]; then
					pib=$(gu32 "$pimg" "$DS" "$g" 4)
					cib=$(gu32 "$img" "$DS" "$g" 4)
					dd if="$pimg" bs=4096 skip="$pib" count=1 of="prev-ib.bin" 2>/dev/null
					dd if="$img" bs=4096 skip="$cib" count=1 of="cur-ib.bin" 2>/dev/null
					setbits cur-ib.bin 1024 >cur-ib.bits
					if [ $((pfl & 1)) -eq 0 ]; then
						setbits prev-ib.bin 1024 >prev-ib.bits
						newinodes=$(comm -13 prev-ib.bits cur-ib.bits | awk -v g="$g" -v ipg=1024 '{ printf "%s%d", (NR > 1 ? " " : ""), g * ipg + $1 + 1 }')
						[ -z "$(comm -23 prev-ib.bits cur-ib.bits)" ] || fail "uninit-$w $prev->$stage g$g freed inodes during a first-use transition; unexpected for the saved workload"
					else
						newinodes=$(awk -v g="$g" -v ipg=1024 '{ printf "%s%d", (NR > 1 ? " " : ""), g * ipg + $1 + 1 }' cur-ib.bits)
					fi
				fi
				want_inodes=$(expected_new_inodes "$w" "$stage" "$g")
				want_blocks=$(expected_new_blocks "$w" "$stage" "$g")
				[ "$newinodes" = "$want_inodes" ] || fail "uninit-$w $prev->$stage g$g new inodes=[$newinodes], want [$want_inodes] from the frozen saved-stage table"
				[ "$newblocks" = "$want_blocks" ] || fail "uninit-$w $prev->$stage g$g new blocks=[$newblocks], want [$want_blocks] from the frozen saved-stage table"
				ninodes=$(printf '%s\n' "$newinodes" | awk '{ print NF }')
				nblocks=$(printf '%s\n' "$newblocks" | awk '{ print NF }')
				[ $((pfb - fb)) -eq "$nblocks" ] || fail "uninit-$w $prev->$stage g$g freeBlocks delta $((pfb - fb)) != $nblocks newly allocated blocks"
				[ $((pfi - fi_)) -eq "$ninodes" ] || fail "uninit-$w $prev->$stage g$g freeInodes delta $((pfi - fi_)) != $ninodes newly allocated inodes"
				ndirs=0
				for ino in $newinodes; do
					[ $(( (ino - 1) / 1024 )) -eq "$g" ] || fail "uninit-$w $prev->$stage g$g new inode $ino does not belong to the cleared lazy group"
					typ=$(inode_type "$img" "$ino")
					wanttyp=$(expected_inode_type "$w" "$stage" "$ino")
					[ "$typ" = "$wanttyp" ] || fail "uninit-$w $prev->$stage g$g new inode $ino type='$typ', want '$wanttyp'"
					[ "$typ" = directory ] && ndirs=$((ndirs + 1))
					gotb=$(bmap0 "$img" "$ino")
					wantb=$(expected_inode_bmap "$w" "$stage" "$ino")
					[ "$gotb" = "$wantb" ] || fail "uninit-$w $prev->$stage g$g new inode $ino logical block 0 maps to '$gotb', want '$wantb'"
					echo "  transition uninit-$w $prev->$stage g$g: new inode $ino type=$typ (group $g) logical-block0=$gotb"
				done
				[ $((ud - pud)) -eq "$ndirs" ] || fail "uninit-$w $prev->$stage g$g usedDirs delta $((ud - pud)) != $ndirs new directories"
				for blk in $newblocks; do
					[ "$blk" -ge $((g * 4096)) ] && [ "$blk" -lt $((g * 4096 + 4096)) ] || fail "uninit-$w $prev->$stage g$g new block $blk is outside the cleared lazy group"
					owner=$(icheck_owner "$img" "$blk")
					wantowner=$(expected_block_owner "$w" "$stage" "$blk")
					[ "$owner" = "$wantowner" ] || fail "uninit-$w $prev->$stage g$g new block $blk owner inode '$owner', want '$wantowner'"
					echo "  transition uninit-$w $prev->$stage g$g: new block $blk (group $g) owner inode $owner"
				done
				if [ "$ninodes" -gt 0 ]; then
					maxidx=$(printf '%s\n' "$newinodes" | awk -v g="$g" -v ipg=1024 'BEGIN { m = -1 } { for (i = 1; i <= NF; i++) { idx = $i - 1 - g * ipg; if (idx > m) m = idx } } END { print m }')
					[ "$iu" -eq $((1024 - maxidx - 1)) ] || fail "uninit-$w $prev->$stage g$g itableUnused=$iu, want $((1024 - maxidx - 1)) after allocating up to index $maxidx"
				else
					[ "$iu" -eq "$piu" ] || fail "uninit-$w $prev->$stage g$g itableUnused changed $piu->$iu without a new inode"
				fi
				echo "  transition uninit-$w $prev->$stage g$g: flags $pfl->$fl cleared=$cleared newInodes=[$newinodes] newBlocks=[$newblocks] freeBlocks $pfb->$fb freeInodes $pfi->$fi_ usedDirs $pud->$ud itableUnused $piu->$iu"
				echo "$stage:$g:$cleared" >>seen
			done <"$cur"
		fi
		prev=$stage
	done
	sort seen >seen.sorted
	sort want >want.sorted
	if ! cmp -s seen.sorted want.sorted; then
		echo "uninit-$w expected lazy transitions (want) vs observed (seen):" >&2
		cat want.sorted >&2
		echo -- >&2
		cat seen.sorted >&2
		fail "uninit-$w lazy transition set does not match the frozen expected transitions"
	fi
	# Final lazy flags after recover must match the saved evidence exactly.
	recover_flags=$(awk '$1 == 4 || $1 == 6 { printf "g%s=%s ", $1, $2 }' "$w-recover.desc")
	case "$w" in
	32) [ "$recover_flags" = "g4=0 g6=3 " ] || fail "uninit-32 recover final lazy flags: $recover_flags, want g4=0 g6=3" ;;
	wide) [ "$recover_flags" = "g4=1 g6=0 " ] || fail "uninit-wide recover final lazy flags: $recover_flags, want g4=1 g6=0" ;;
	esac
	echo "uninit-$w: frozen lazy transition set verified; final recover lazy flags $recover_flags"
done

# Saved images must be byte-identical after all inspection.
: >all.after
for w in 32 wide; do
	for stage in base linux1 goos1 linux2 goos2 dirty recover; do
		img="$root/$stage/uninit-$w.img"
		printf '%s  %s/%s\n' "$(sha "$img")" "$w" "$stage" >>all.after
	done
done
if ! cmp -s all.before all.after; then
	echo "saved stage image hashes changed during inspection:" >&2
	diff all.before all.after >&2 || true
	fail "saved images were modified"
fi
echo "check-uninit-handoff-transitions: inside-container proof complete; all 14 saved images unmodified"
cat all.before
# --- M8B HANDOFF TRANSITIONS INNER SCRIPT END ---
