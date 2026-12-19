#!/bin/sh
# Check the boot script's window assertions without booting a guest.
set -eu

here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/goos-boot-test.XXXXXX")
trap 'rm -rf "$work"' EXIT

# Use the harness helpers and its actual assertion, without its guest setup.
sed '/^trap cleanup EXIT/,$d' "$here/qemu_boot.sh" >"$work/helpers"
grep '^[[:space:]]*require_window storage.fat32-volume-after-stall ' "$here/qemu_boot.sh" >"$work/assertion"
[ "$(wc -l <"$work/assertion" | tr -d ' ')" -eq 1 ]

attempt() {
	(
		. "$work/helpers"
		stall_log=$work/serial
		. "$work/assertion"
	) >"$work/result" 2>&1
}

command='cat /home/.validation-fat32-recovery; echo after-fat32-stall'
for prompt in 'goos> ' ''; do
	printf '%s%s\r\npersistent\r\nCAT_PROCESS_OK\r\nafter-fat32-stall\r\n' "$prompt" "$command" >"$work/serial"
	if ! attempt; then
		cat "$work/result" >&2
		echo 'FAIL boot recovery assertion: successful read rejected' >&2
		exit 1
	fi
done

# Earlier reads and later output cannot substitute for this command's data.
for output in 'cat: storage did not answer in time' ''; do
	printf 'persistent\r\n%s\r\n%s\r\nafter-fat32-stall\r\npersistent\r\n' "$command" "$output" >"$work/serial"
	if attempt; then
		echo 'FAIL boot recovery assertion: missing read accepted' >&2
		exit 1
	fi
	grep -q '^FAIL storage.fat32-volume-after-stall$' "$work/result"
done

printf 'persistent\r\nafter-fat32-stall\r\n' >"$work/serial"
if attempt; then
	echo 'FAIL boot recovery assertion: missing command accepted' >&2
	exit 1
fi

# A command the guest never ran leaves its window open; a later read must not
# close it.
printf '%s\r\nls /tmp\r\npersistent\r\n' "$command" >"$work/serial"
if attempt; then
	echo 'FAIL boot recovery assertion: open window accepted' >&2
	exit 1
fi

echo 'PASS boot recovery assertion'

# Child output and prompt redraws can arrive before PID 1's completion reply.
# Drive the real helper with deterministic log events instead of a guest or
# sleeps: only a fresh shell acknowledgement may release the next command.
(
	. "$work/helpers"
	log=$work/ready-serial
	: >"$log"
	shell_ready_limit=5
	shell_ready_sequence=1
	ready_step=0
	sleep() {
		ready_step=$((ready_step + 1))
		case $ready_step in
		1) printf 'after-command\r\n' >>"$log" ;;
		2) printf 'SHELL_READY token=1\r\ngoos> \r\n' >>"$log" ;;
		3) printf 'SHELL_READY token=2\r\ngoos> \r\n' >>"$log" ;;
		*) exit 1 ;;
		esac
	}
	send_after_done 'echo after-command' '^after-command$' >"$work/sent"
	[ "$ready_step" -eq 3 ] || exit 1
	[ "$(cat "$work/sent")" = 'echo after-command; __boot_ready 2' ] || exit 1
	# The same output pattern is valid again, but neither the old output nor
	# the previous acknowledgement may release this second command.
	ready_step=0
	sleep() {
		ready_step=$((ready_step + 1))
		case $ready_step in
		1) printf 'SHELL_READY token=3\r\n' >>"$log" ;;
		2) printf 'after-command\r\ngoos> \r\n' >>"$log" ;;
		*) exit 1 ;;
		esac
	}
	send_after_done 'echo after-command' '^after-command$' >"$work/sent"
	[ "$ready_step" -eq 2 ] || exit 1
	[ "$(cat "$work/sent")" = 'echo after-command; __boot_ready 3' ] || exit 1
	# The serial reader can see both completion records before the first poll.
	# Simulate that by writing them when the helper sends the command.
	printf() {
		command printf "$@"
		command printf 'CONFIG_RESTARTED_OK\r\nSHELL_READY token=4\r\ngoos> \r\n' >>"$log"
	}
	sleep() { exit 1; }
	send_after_done 'fault config' 'CONFIG_RESTARTED_OK$' 3 >"$work/sent"
	[ "$(cat "$work/sent")" = 'fault config; __boot_ready 4' ] || exit 1
) || { echo 'FAIL boot shell-ready acknowledgement' >&2; exit 1; }

# A missing completion, missing expected output, stale output, or a redraw
# must fail within the bound and must not allow the next command to be sent.
for missing in completion output fresh-output; do
	if (
		. "$work/helpers"
		log=$work/ready-serial
		printf 'goos> \r\nSHELL_READY token=1\r\n' >"$log"
		if [ "$missing" = fresh-output ]; then
			printf 'after-command\r\n' >>"$log"
		fi
		shell_ready_limit=3
		shell_ready_sequence=1
		ready_step=0
		sleep() {
			ready_step=$((ready_step + 1))
			[ "$ready_step" -le "$shell_ready_limit" ] || exit 1
			if [ "$ready_step" -eq 1 ]; then
				case $missing in
				completion) printf 'after-command\r\ngoos> \r\n' >>"$log" ;;
				*) printf 'SHELL_READY token=2\r\ngoos> \r\n' >>"$log" ;;
				esac
			fi
		}
		send_after_done 'echo after-command' '^after-command$'
		printf 'next-command-must-not-be-sent\n'
	) >"$work/result" 2>&1; then
		echo "FAIL boot shell-ready: missing $missing accepted" >&2
		exit 1
	fi
	grep -q '^FAIL timeout.shell-ready$' "$work/result"
	grep -q 'after 3 polls' "$work/result"
	if grep -q 'next-command-must-not-be-sent' "$work/result"; then
		echo 'FAIL boot shell-ready: continued after timeout' >&2
		exit 1
	fi
done

echo 'PASS boot shell-ready acknowledgement'

# Validation markers can be preceded by terminal control output when the
# prompt is redrawn, but not by ordinary text from an echoed command or an
# unrelated line. Partial marker text is not a marker.
(
	. "$work/helpers"
	markers=$work/markers
	printf 'WRITE_PROCESS_OK\r\n' >"$markers"
	printf 'goos> \033[KWRITE_PROCESS_OK\r\n' >>"$markers"
	printf '\033[0m\033[2J\033[HGFM_EXIT_OK\r\n' >>"$markers"
	printf 'goos> TTY_RESTARTED_OK\r\n' >>"$markers"
	printf 'goos> echo WRITE_PROCESS_OK\r\n' >>"$markers"
	printf 'goos> echo GFM_EXIT_OK\r\n' >>"$markers"
	printf 'goos> WRITE_PROCESS_OK_EXTRA\r\n' >>"$markers"
	printf 'goos> XWRITE_PROCESS_OK\r\n' >>"$markers"
	[ "$(marker_count "$markers" 'WRITE_PROCESS_OK$')" -eq 2 ] || exit 1
	[ "$(marker_count "$markers" 'GFM_EXIT_OK$')" -eq 1 ] || exit 1
	[ "$(marker_count "$markers" 'TTY_RESTARTED_OK$')" -eq 1 ] || exit 1
	# UI readiness strings are literal output from the viewer/editor/manager;
	# counting a fresh baseline occurrence detects completion of rendering.
	ui=$work/ui
	printf '\033[24;1H/system/motd  size 16  offset 0  0%%\r\n' >"$ui"
	printf '\033[24;1H/home/fm/note.txt  size 11  offset 0  0%%\r\n' >>"$ui"
	printf '...└─ 1 entry ─┘\r\n' >>"$ui"
	printf 'F2 Save  F3 Save As  F10 Quit\r\n' >>"$ui"
	printf '/home/fm/note.txt [modified] 1:2\r\n' >>"$ui"
	printf 'goos> echo F2 Save /system/motd  size 16 [modified]\r\n' >>"$ui"
	[ "$(log_count "$ui" '/system/motd  size 16')" -eq 2 ] || exit 1
	[ "$(log_count "$ui" '/home/fm/note.txt  size 11')" -eq 1 ] || exit 1
	[ "$(log_count "$ui" '1 entry')" -eq 1 ] || exit 1
	[ "$(log_count "$ui" 'F2 Save')" -eq 2 ] || exit 1
	[ "$(log_count "$ui" '\[modified\]')" -eq 2 ] || exit 1
) || { echo 'FAIL boot validation marker matching' >&2; exit 1; }

echo 'PASS boot validation marker matching'

# A prompt-looking line printed by a command (config get system.shell.prompt)
# is stale output, not shell readiness. Only a prompt after the matching
# SHELL_READY token releases the next command.
(
	. "$work/helpers"
	shell_ready_limit=2
	sleep() { :; }
	stale=$work/stale-prompt
	printf 'goos> config get system.shell.prompt\r\ngoos> \r\nCONFIG_GET_OK\r\nSHELL_READY token=3\r\n' >"$stale"
	if ( wait_for_shell_prompt "$stale" 'SHELL_READY token=3' 2 ); then
		echo 'accepted a prompt before the acknowledgement' >&2
		exit 1
	fi
	printf 'goos> ' >>"$stale"
	wait_for_shell_prompt "$stale" 'SHELL_READY token=3' 2
) >"$work/prompt-result" 2>&1 || { cat "$work/prompt-result" >&2; echo 'FAIL boot prompt ownership' >&2; exit 1; }

echo 'PASS boot prompt ownership'
