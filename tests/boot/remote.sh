#!/bin/sh
# Two sequential boots of one disposable installed disk; no native rebuilds.
# Run from the repository root: remote.sh ISO OVMF_CODE SYSTEM_TREE.
set -eu
[ "$#" = 3 ] || { echo 'usage: remote.sh ISO OVMF_CODE SYSTEM_TREE' >&2; exit 2; }
for tool in python3 ssh sftp ssh-keygen ssh-keyscan qemu-system-x86_64 go; do
 command -v "$tool" >/dev/null || { echo "remote: $tool required" >&2; exit 2; }
done
read -r _hz _diag validation _opt _variant <build/config/build
[ "$validation" = 1 ] || { echo 'remote: VALIDATION=1 build required' >&2; exit 2; }
work=$(go run ./tools/scratch goos-remote-test.)
printf 'remote report: %s\n' "$work"
# This host-only probe asks for forbidden SSH messages with want-reply=true.
# OpenSSH remains the interoperability, authentication and terminal client.
cat >"$work/requests.go" <<'GO'
package main
import (
 "encoding/binary"
 "encoding/hex"
 "fmt"
 "io"
 "net"
 "os"
 "strings"
 "time"
 "golang.org/x/crypto/ssh"
 "golang.org/x/crypto/ssh/knownhosts"
)
func die(err error) { fmt.Fprintln(os.Stderr, err); os.Exit(1) }
func main() {
 if len(os.Args)!=7 { die(fmt.Errorf("usage: requests ADDRESS KEY KNOWN_HOSTS HOST_ALIAS USER MODE")) }
 mode:=os.Args[6]
 key,err:=os.ReadFile(os.Args[2]); if err!=nil {die(err)}
 signer,err:=ssh.ParsePrivateKey(key); if err!=nil {die(err)}
 verify,err:=knownhosts.New(os.Args[3]); if err!=nil {die(err)}
 cfg:=&ssh.ClientConfig{User:os.Args[5], Auth:[]ssh.AuthMethod{ssh.PublicKeys(signer)}, Timeout:10*time.Second,
  Config:ssh.Config{KeyExchanges:[]string{"curve25519-sha256"}, Ciphers:[]string{"aes128-gcm@openssh.com"}},
  HostKeyAlgorithms:[]string{"ssh-ed25519"}, HostKeyCallback:func(_ string,a net.Addr,k ssh.PublicKey)error{return verify(net.JoinHostPort(os.Args[4],"22"),a,k)}}
 dial:=func()*ssh.Client{c,e:=ssh.Dial("tcp",os.Args[1],cfg);if e!=nil{die(e)};return c}
 // Each rejected request gets a new connection: refusal may close its channel.
 for _,test:=range []struct{name string;data []byte}{
  {"exec-malformed",[]byte{0,0,0,5,'x'}},
  {"exec-oversized",ssh.Marshal(struct{Command string}{strings.Repeat("x",4097)})},
  {"subsystem",ssh.Marshal(struct{Name string}{"sftp"})},
  {"env",ssh.Marshal(struct{Name,Value string}{"LD_PRELOAD","forbidden"})},
  {"auth-agent-req@openssh.com",nil},
  {"x11-req",ssh.Marshal(struct{Single bool;Protocol,Cookie string;Screen uint32}{false,"MIT-MAGIC-COOKIE-1","00000000000000000000000000000000",0})},
 } {
  if mode!=test.name {continue}
  c:=dial();ch,requests,e:=c.OpenChannel("session",nil);if e!=nil{die(e)};go ssh.DiscardRequests(requests)
  request:=test.name;if strings.HasPrefix(request,"exec-"){request="exec"}
  accepted,e:=ch.SendRequest(request,true,test.data)
  if e!=nil||accepted {die(fmt.Errorf("%s: require explicit failure reply, accepted=%v error=%v",test.name,accepted,e))}
  fmt.Printf("REJECT %s\n",test.name);ch.Close();c.Close();return
 }
 if mode=="pty-exec" || mode=="second-exec" || mode=="exec-shell" || mode=="exec-pty" {
  c:=dial();ch,requests,e:=c.OpenChannel("session",nil);if e!=nil{die(e)};go ssh.DiscardRequests(requests)
  request:="exec";payload:=ssh.Marshal(struct{Command string}{"sleep 60"})
  if mode=="pty-exec" {request="pty-req";payload=ssh.Marshal(struct{Term string;Columns,Rows,Width,Height uint32;Modes string}{"xterm",80,24,0,0,"\x00"})}
  accepted,e:=ch.SendRequest(request,true,payload);if e!=nil||!accepted{die(fmt.Errorf("initial %s refused: %v",request,e))}
  request="exec";payload=ssh.Marshal(struct{Command string}{"uname"})
  if mode=="exec-shell" {request="shell";payload=nil}
  if mode=="exec-pty" {request="pty-req";payload=ssh.Marshal(struct{Term string;Columns,Rows,Width,Height uint32;Modes string}{"xterm",80,24,0,0,"\x00"})}
  accepted,e=ch.SendRequest(request,true,payload)
  if e!=nil||accepted{die(fmt.Errorf("%s: require failure reply accepted=%v error=%v",mode,accepted,e))}
  fmt.Printf("REJECT %s\n",mode);ch.Close();c.Close();return
 }
 name:=func(s string)[]byte{return ssh.Marshal(struct{Name string}{s})}
 pty:=ssh.Marshal(struct{Term string;Columns,Rows,Width,Height uint32;Modes string}{"xterm",80,24,0,0,"\x00"})
 steps:=map[string][]struct{request string;data []byte;accept bool}{
  "subsystem-unknown":{{"subsystem",name("netconf"),false},{"subsystem",name("sftp"),true}},
  "pty-subsystem":{{"pty-req",pty,true},{"subsystem",name("sftp"),false}},
  "exec-subsystem":{{"exec",ssh.Marshal(struct{Command string}{"sleep 60"}),true},{"subsystem",name("sftp"),false}},
  "subsystem-shell":{{"subsystem",name("sftp"),true},{"shell",nil,false}},
  "subsystem-exec":{{"subsystem",name("sftp"),true},{"exec",ssh.Marshal(struct{Command string}{"uname"}),false}},
  "subsystem-pty":{{"subsystem",name("sftp"),true},{"pty-req",pty,false}},
  "subsystem-second":{{"subsystem",name("sftp"),true},{"subsystem",name("sftp"),false}},
 }
 if script,found:=steps[mode];found {
  c:=dial();ch,requests,e:=c.OpenChannel("session",nil);if e!=nil{die(e)};go ssh.DiscardRequests(requests)
  for _,step:=range script {
   accepted,e:=ch.SendRequest(step.request,true,step.data)
   if e!=nil||accepted!=step.accept{die(fmt.Errorf("%s: %s accepted=%v error=%v",mode,step.request,accepted,e))}
  }
  fmt.Printf("REJECT %s\n",mode);ch.Close();c.Close();return
 }
 // stale-open prints a live handle; stale-read presents it to a new session.
 if strings.HasPrefix(mode,"stale-") {
  c:=dial();ch,requests,e:=c.OpenChannel("session",nil);if e!=nil{die(e)};go ssh.DiscardRequests(requests)
  if accepted,e:=ch.SendRequest("subsystem",true,name("sftp"));e!=nil||!accepted{die(fmt.Errorf("sftp refused: %v",e))}
  exchange:=func(body []byte)[]byte{
   frame:=binary.BigEndian.AppendUint32(nil,uint32(len(body)));if _,e:=ch.Write(append(frame,body...));e!=nil{die(e)}
   var size [4]byte;if _,e:=io.ReadFull(ch,size[:]);e!=nil{die(e)}
   reply:=make([]byte,binary.BigEndian.Uint32(size[:]));if _,e:=io.ReadFull(ch,reply);e!=nil{die(e)};return reply
  }
  if reply:=exchange([]byte{1,0,0,0,3});reply[0]!=2{die(fmt.Errorf("handshake %x",reply))}
  if mode=="stale-open" {
   body:=binary.BigEndian.AppendUint32([]byte{3,0,0,0,9},uint32(len("sftp-persist.bin")));body=append(body,"sftp-persist.bin"...);body=append(body,0,0,0,1,0,0,0,0)
   reply:=exchange(body);if reply[0]!=102{die(fmt.Errorf("open %x",reply))}
   fmt.Printf("%x\n",reply[9:]);ch.Close();c.Close();return
  }
  old,e:=hex.DecodeString(strings.TrimPrefix(mode,"stale-read-"));if e!=nil{die(e)}
  // Fill the slots a reused table would hand out before presenting the handle.
  body:=binary.BigEndian.AppendUint32([]byte{3,0,0,0,8},uint32(len("sftp-persist.bin")));body=append(body,"sftp-persist.bin"...);body=append(body,0,0,0,1,0,0,0,0)
  if reply:=exchange(body);reply[0]!=102{die(fmt.Errorf("open %x",reply))}
  body=binary.BigEndian.AppendUint32([]byte{5,0,0,0,10},uint32(len(old)));body=append(body,old...);body=append(body,0,0,0,0,0,0,0,0,0,0,0,16)
  reply:=exchange(body)
  if reply[0]!=101||binary.BigEndian.Uint32(reply[5:])!=4{die(fmt.Errorf("stale handle answered %x",reply))}
  fmt.Println("REJECT stale-handle");ch.Close();c.Close();return
 }
 if mode=="second-session" {
 c:=dial()
 ch,requests,err:=c.OpenChannel("session",nil);if err!=nil{die(err)};go ssh.DiscardRequests(requests)
 second,_,err:=c.OpenChannel("session",nil);if err==nil{second.Close();die(fmt.Errorf("second session channel accepted"))}
 if _,ok:=err.(*ssh.OpenChannelError);!ok{die(fmt.Errorf("second session: not channel refusal: %v",err))}
 fmt.Println("REJECT second-session");ch.Close();c.Close();return
 }
 if mode=="direct-tcpip" {
 c:=dial()
 direct,_,err:=c.OpenChannel("direct-tcpip",ssh.Marshal(struct{Host string;Port uint32;Origin string;OriginPort uint32}{"127.0.0.1",22,"127.0.0.1",12345}))
 if err==nil{direct.Close();die(fmt.Errorf("direct-tcpip accepted"))}
 if _,ok:=err.(*ssh.OpenChannelError);!ok{die(fmt.Errorf("direct-tcpip: not channel refusal: %v",err))}
 fmt.Println("REJECT direct-tcpip");c.Close();return
 }
 if mode=="tcpip-forward" {
 c:=dial();accepted,_,err:=c.SendRequest("tcpip-forward",true,ssh.Marshal(struct{Host string;Port uint32}{"127.0.0.1",9000}))
 if err!=nil||accepted{die(fmt.Errorf("tcpip-forward: require explicit failure reply: accepted=%v error=%v",accepted,err))}
 fmt.Println("REJECT tcpip-forward");c.Close();return
 }
 die(fmt.Errorf("unknown probe %s",mode))
}
GO
go build -o "$work/requests" "$work/requests.go"
python3 -I - "$1" "$2" "$3" "$work" <<'PY'
import base64
import errno
import fcntl
import hashlib
import os
from pathlib import Path
import pty
import re
import shutil
import signal
import socket
import struct
import subprocess
import sys
import termios
import time
import tty

iso, firmware, source, work = map(lambda p: Path(p).resolve(), sys.argv[1:])
for path in (iso, firmware, source):
    if not path.exists():
        raise SystemExit(f"remote: missing input {path}")
for name in ("remoted", "remoted-worker", "shell", "sftpd"):
    if not (source / "system/services" / name).is_file():
        raise SystemExit(f"remote: missing service {name}")
for name in ("remote", "gview", "gfm", "sleep", "cat", "echo", "ps", "head", "tail",
             "grep", "wc", "find", "hexdump", "hostname", "date"):
    if not (source / "system/bin" / name).is_file():
        raise SystemExit(f"remote: missing command {name}")
report = (work / "checks.tsv").open("w", buffering=1)
report.write("check\tresult\tdetail\n")
checks = 0
children = []
terminals = []
guest = None
serial = None
boot_number = 0
PROMPT = rb"(?:^|\n)(?:\x1b\[[0-9;?]*[A-Za-z])*goos> $"
REMOTE_USER = "remote-admin"
AUTHORIZED_KEYS_PATH = "/home/user/remote-keys/authorized_keys"
CORRUPT_HOST_KEY_PATH = "/state/security/ssh/corrupt_host_ed25519_key"
RECOVERED_HOST_KEY_PATH = "/state/security/ssh/recovered_host_ed25519_key"
REKEY_OUTPUT_PATH = "/home/user/remote-rekey.txt"


def fail(name, detail):
    report.write(f"{name}\tfail\t{detail}\n")
    # Capture retained service logs before finally stops the failed guest.
    if guest is not None and guest.poll() is None and serial is not None:
        for command in ("log", "services", "ps"):
            try:
                start = serial_log.stat().st_size
                serial.write(command.encode() + b"\n")
                serial.flush()
                end = time.monotonic() + 5
                while time.monotonic() < end:
                    if re.search(PROMPT, serial_log.read_bytes()[start:]):
                        break
                    if guest.poll() is not None:
                        break
                    time.sleep(0.05)
            except (OSError, ValueError):
                break
    raise RuntimeError(f"{name}: {detail}; evidence in {work}")


def require(name, condition, detail):
    global checks
    if not condition:
        fail(name, detail)
    report.write(f"{name}\tpass\t{detail}\n")
    checks += 1


def identity_fingerprint(public_key):
    """Return the identity store's SHA-256 digest of raw Ed25519 key bytes."""
    fields = public_key.read_text().split()
    require("identity-fingerprint-key", len(fields) >= 2, "authorized-keys line has a key field")
    wire = base64.b64decode(fields[1], validate=True)
    require("identity-fingerprint-format", len(wire) >= 32, "Ed25519 key blob has key bytes")
    digest = hashlib.sha256(wire[-32:]).digest()
    return "SHA256:" + base64.b64encode(digest).decode().rstrip("=")


def run(args, timeout=30, env=None, input_data=None):
    return subprocess.run(list(map(str, args)), stdout=subprocess.PIPE,
                          stderr=subprocess.PIPE, timeout=timeout, env=env, input=input_data)


def wait_until(predicate, detail, timeout=30):
    end = time.monotonic() + timeout
    while time.monotonic() < end:
        for terminal in terminals:
            terminal.pump()
        result = predicate()
        if result:
            return result
        if guest is not None and guest.poll() is not None:
            fail("guest-exited", detail)
        time.sleep(0.05)
    fail("timeout", detail)


# Bind two ephemeral localhost ports together before releasing them to QEMU.
# A collision at QEMU startup fails this run rather than selecting a fixed port.
sockets = [socket.socket(), socket.socket()]
for sock in sockets:
    sock.bind(("127.0.0.1", 0))
ports = [sock.getsockname()[1] for sock in sockets]
for sock in sockets:
    sock.close()
for name in ("login", "wrong", "second", "migration"):
    result = run(["ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", f"goos-{name}-test", "-f", work / name])
    require(f"fixture.{name}", result.returncode == 0, "disposable host-only Ed25519 identity")
shutil.copytree(source, work / "tree")
authorized = work / "tree" / str(Path(AUTHORIZED_KEYS_PATH).parent).lstrip("/")
authorized.mkdir(parents=True, exist_ok=True)
shutil.copyfile(work / "login.pub", authorized / "authorized_keys")
shutil.copyfile(work / "migration.pub", authorized / "migration_keys")
(work / "tree/home/migrated").mkdir()
corrupt = work / "tree" / CORRUPT_HOST_KEY_PATH.lstrip("/")
corrupt.parent.mkdir(parents=True, exist_ok=True)
corrupt.write_bytes(b"CORRUPT_ALT_HOST_KEY\n")
(work / "tree" / REKEY_OUTPUT_PATH.lstrip("/")).write_bytes(b"R" * 2048 + b"\n")
persisted_config = work / "tree/state/config"
previous = persisted_config.read_bytes() if persisted_config.exists() else b""
if previous and not previous.endswith(b"\n"):
    previous += b"\n"
persisted_config.write_bytes(previous + (
    "system.remote.enabled bool true\n"
    "system.remote.port uint 0\n"
    f"system.remote.user text {REMOTE_USER}\n"
    f"system.remote.authorized-keys text {AUTHORIZED_KEYS_PATH}\n"
    f"system.remote.host-key text {CORRUPT_HOST_KEY_PATH}\n").encode())
# Wide, recognizable text proves both initial and resized viewer geometry.
(work / "tree/home/user/remote-view.txt").write_text("G" * 150 + "\nREMOTE_VIEW_BODY\n")
(work / "tree/home/user/admin-lines.txt").write_bytes(b"one\ntwo\nthree\n")
(work / "tree/home/user/admin-bytes.bin").write_bytes(b"\x00\x01ABC\xff")
# Long names make this listing span several VFS directory batches.
SFTP_MANY = 120
many = work / "tree/home/user/sftp-many"
many.mkdir()
for index in range(SFTP_MANY):
    (many / f"entry-{index:03d}-{'n' * 80}").write_bytes(b"m")
(work / "tree/home/user/sftp-second-root").mkdir()
(work / "tree/home/user/sftp-second-root/second-root-marker").write_bytes(b"second")
require("image.no-private-key", not (work / "tree/state/security/ssh/ssh_host_ed25519_key").exists(),
        "the image does not supply a server identity")
result = run(["go", "run", "./tools/mkfat32", "-new", "-tree", work / "tree", work / "disk.img"], timeout=120)
(work / "mkfat32.log").write_bytes(result.stdout + result.stderr)
require("disk.install", result.returncode == 0, "one disposable FAT32 disk")
(work / "host-tools.log").write_bytes(run(["ssh", "-V"]).stderr)
known = work / "known_hosts"
known.write_text("")


def boot():
    global guest, serial, serial_log, boot_number
    boot_number += 1
    if boot_number > 2:
        fail("boot-budget", "at most two guest boots")
    serial_log = work / f"guest-{boot_number}.log"
    output = serial_log.open("wb")
    net = f"user,id=net0,hostfwd=tcp:127.0.0.1:{ports[0]}-:22,hostfwd=tcp:127.0.0.1:{ports[1]}-:2222"
    args = ["qemu-system-x86_64", "-machine", "q35", "-smp", os.environ.get("SMP", "1"),
            "-accel", "tcg,thread=multi", "-m", os.environ.get("MEMORY", "512M"),
            "-drive", f"if=pflash,format=raw,readonly=on,file={firmware}",
            "-serial", "stdio", "-display", "none", "-no-reboot", "-cdrom", str(iso),
            "-drive", f"if=none,id=goosdisk,format=raw,file={work / 'disk.img'}",
            "-device", "virtio-blk-pci,drive=goosdisk,disable-modern=on", "-netdev", net,
            "-device", "virtio-net-pci,netdev=net0,disable-modern=on,mac=52:54:00:12:34:56,addr=0x4"]
    guest = subprocess.Popen(args, stdin=subprocess.PIPE, stdout=output, stderr=subprocess.STDOUT)
    output.close()
    children.append(guest)
    serial = guest.stdin
    wait_until(lambda: re.search(PROMPT, serial_log.read_bytes()), "serial shell prompt", 120)
    wait_until(lambda: b"NETD_READY 10.0.2." in serial_log.read_bytes(), "native DHCP ready", 90)
    wait_until(lambda: re.search(rb"^BLOCK_DRIVER_REPLACED_OK\r?$", serial_log.read_bytes(), re.MULTILINE),
               "validation storage driver replacement", 90)
    require(f"boot{boot_number}.ready", True, "installed shell and native network ready")


console_token = 0


def console(command, marker=None):
    global console_token
    start = serial_log.stat().st_size
    console_token += 1
    serial.write(f"{command}; __boot_ready {console_token}\n".encode())
    serial.flush()
    acknowledgement = re.compile(rb"(?:^|\n)SHELL_READY token=" + str(console_token).encode() + rb"\r?\n")

    def completed():
        data = serial_log.read_bytes()[start:]
        ack = acknowledgement.search(data)
        return data[:ack.end()] if ack else None

    data = wait_until(completed, f"serial command completed: {command}", 60)
    if marker is not None and not re.search(marker, data):
        fail("console-evidence", f"{command}: missing {marker!r}")
    return data


def config(name, value):
    console(f"config set system.remote.{name} {value}", rb"CONFIG_SET_OK")


def status(**expected):
    data = console("remote status", rb"service=running")
    lines = re.findall(rb"(?:^|\n)(service=running[^\r\n]*)", data)
    if len(lines) != 1:
        fail("status-evidence", "exactly one complete remote status line")
    fields = dict(item.split("=", 1) for item in lines[0].decode().split() if "=" in item)
    for key, value in expected.items():
        if fields.get(key) != str(value):
            fail("status-evidence", f"{key}={value}, received {fields}")
    return fields


def counts(sessions=0, pending=0):
    end = time.monotonic() + 30
    while time.monotonic() < end:
        fields = status()
        if fields.get("sessions") == str(sessions) and fields.get("pending") == str(pending):
            return fields
        for terminal in terminals:
            terminal.pump()
        time.sleep(0.25)
    fail("session-cleanup", f"PID1 counts sessions={sessions} pending={pending}")


def inventory():
    data = console("ps", rb"PS_PROCESS_OK")
    return {int(pid): name.decode() for pid, name in
            re.findall(rb"^([0-9]+)[ \t]+native[ \t]+\S+[ \t]+[0-9]+[ \t]+[0-9]+[ \t]+(\S+)\r?$", data, re.MULTILINE)}


def running_sleep():
    return {pid for pid, name in inventory().items() if name.rsplit("/", 1)[-1] == "sleep"}


def reload_ok():
    data = console("remote reload")
    require("reload.accepted", b"exit status:" not in data and b"SHELL_EXEC_OK" in data,
            "successful explicit service reload")


def scan(port):
    result = run(["ssh-keyscan", "-T", "15", "-p", port, "-t", "ed25519", "127.0.0.1"], 30)
    return [line for line in result.stdout.splitlines() if b" ssh-ed25519 " in line]


def pin_identity(port, fingerprint, initial=False):
    lines = scan(port)
    require(f"boot{boot_number}.hostkey-scan", len(lines) == 1, "one Ed25519 host key from native listener")
    public = b" ".join(lines[0].split()[1:3])
    candidate = work / f"scanned-{boot_number}-{port}.pub"
    candidate.write_bytes(public + b"\n")
    result = run(["ssh-keygen", "-l", "-E", "sha256", "-f", candidate])
    require(f"boot{boot_number}.hostkey-fingerprint", result.returncode == 0 and
            fingerprint.encode() in result.stdout.split(), "serial fingerprint matches scanned host key")
    if initial:
        known.write_bytes(b"goos-remote-test " + public + b"\n")
    else:
        require(f"boot{boot_number}.hostkey-persisted", known.read_bytes() == b"goos-remote-test " + public + b"\n",
                "exact pinned key unchanged across reload/reboot")
    counts()


def ssh_args(port, name, key="login", extra=(), user=REMOTE_USER):
    return ["ssh", "-F", "/dev/null", "-vv", "-E", str(work / f"{name}.debug.log"),
            "-p", str(port), "-i", str(work / key), "-o", "IdentitiesOnly=yes", "-o", "IdentityAgent=none",
            "-o", "BatchMode=yes", "-o", "ConnectTimeout=15", "-o", "ConnectionAttempts=1",
            "-o", "StrictHostKeyChecking=yes", "-o", f"UserKnownHostsFile={known}",
            "-o", "GlobalKnownHostsFile=/dev/null", "-o", "HostKeyAlias=goos-remote-test",
            "-o", "KexAlgorithms=curve25519-sha256", "-o", "Ciphers=aes128-gcm@openssh.com",
            "-o", "HostKeyAlgorithms=ssh-ed25519", "-o", "PubkeyAcceptedAlgorithms=ssh-ed25519",
            "-o", "SendEnv=-*", *extra, f"{user}@127.0.0.1"]


def ssh_exec(port, name, command, key="login", input_data=None, expected=0, sessions=0, prompt_value=False):
    result = run([*ssh_args(port, name, key, extra=("-T",)), command], 30, input_data=input_data)
    (work / f"{name}.stdout.log").write_bytes(result.stdout)
    (work / f"{name}.stderr.log").write_bytes(result.stderr)
    require(name + ".status", result.returncode == expected,
            f"native exit status {expected}, received {result.returncode}; stderr={result.stderr!r}")
    stdout = result.stdout.removeprefix(b"goos> \n") if prompt_value else result.stdout
    require(name + ".no-terminal", b"goos> " not in stdout and b"\r" not in result.stdout,
            "one-shot command has no prompt or PTY newline conversion")
    counts(sessions=sessions)
    return result


def sftp_args(port, name, extra=()):
    return ["sftp", "-F", "/dev/null", "-vv", "-P", str(port), "-i", str(work / "login"),
            "-o", "IdentitiesOnly=yes", "-o", "IdentityAgent=none", "-o", "BatchMode=yes",
            "-o", "ConnectTimeout=15", "-o", "StrictHostKeyChecking=yes", "-o", f"UserKnownHostsFile={known}",
            "-o", "GlobalKnownHostsFile=/dev/null", "-o", "HostKeyAlias=goos-remote-test",
            "-o", "KexAlgorithms=curve25519-sha256", "-o", "Ciphers=aes128-gcm@openssh.com",
            "-o", "HostKeyAlgorithms=ssh-ed25519", "-o", "PubkeyAcceptedAlgorithms=ssh-ed25519",
            *extra, f"{REMOTE_USER}@127.0.0.1"]


def sftp_batch(port, name, commands, expected=0, extra=(), sessions=0, timeout=300):
    """Run one standard OpenSSH batch. A leading - lets a command fail and go on."""
    script = work / f"{name}.batch"
    script.write_text("\n".join(commands) + "\n")
    result = run(sftp_args(port, name, ("-b", script, *extra)), timeout)
    (work / f"{name}.stdout.log").write_bytes(result.stdout)
    (work / f"{name}.stderr.log").write_bytes(result.stderr)
    require(name + ".status", result.returncode == expected,
            f"sftp exit {expected}, received {result.returncode}; stderr tail={result.stderr[-400:]!r}")
    counts(sessions=sessions)
    return result


def sha256(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def running_sftpd():
    return {pid for pid, name in inventory().items() if name.rsplit("/", 1)[-1] == "sftpd"}


def sftp_failed(result, command, message):
    # sftp echoes each batch command to stdout, and reports failures on stderr.
    return message.encode() in result.stderr and f"sftp> {command}".encode() in result.stdout


def log_records(data):
    return re.findall(rb"^\[[^\r\n]+Z\] (DEBUG|INFO |WARN |ERROR) ([^\[\r\n]+)\[[0-9]+\]: ([^\r\n]*)\r?$",
                      data, re.MULTILINE)


class Terminal:
    def __init__(self, port, name, extra=(), key="login"):
        self.name, self.rows, self.columns = name, 24, 80
        self.stdout = bytearray()
        self.path = work / f"{name}.stdout.log"
        self.output = self.path.open("wb", buffering=0)
        self.error_path = work / f"{name}.stderr.log"
        self.error = self.error_path.open("wb", buffering=0)
        self.master, slave = pty.openpty()
        tty.setraw(slave)
        fcntl.ioctl(slave, termios.TIOCSWINSZ, struct.pack("HHHH", self.rows, self.columns, 0, 0))
        self.process = subprocess.Popen(ssh_args(port, name, key=key, extra=("-tt", *extra)), stdin=slave,
                                        stdout=slave, stderr=self.error, start_new_session=True,
                                        env={**os.environ, "TERM": "xterm"})
        os.close(slave)
        os.set_blocking(self.master, False)
        children.append(self.process)
        terminals.append(self)
        self.query_tail = b""

    def pump(self):
        while True:
            try:
                data = os.read(self.master, 65536)
            except OSError as error:
                if error.errno in (errno.EAGAIN, errno.EIO):
                    return
                raise
            if not data:
                return
            self.stdout.extend(data)
            self.output.write(data)
            # A minimal terminal emulator answers only actual size-query DSRs.
            queries = self.query_tail + data
            for _ in range(queries.count(b"\x1b[6n")):
                os.write(self.master, f"\x1b[{self.rows};{self.columns}R".encode())
            self.query_tail = queries[-3:]

    def wait(self, pattern, start=0, timeout=30):
        return wait_until(lambda: re.search(pattern, self.stdout[start:]),
                          f"{self.name}: {pattern!r}", timeout)

    def send(self, data):
        os.write(self.master, data)

    def command(self, text):
        self.pump()
        start = len(self.stdout)
        self.send(text.encode() + b"\n")
        self.wait(PROMPT, start)
        return bytes(self.stdout[start:])

    def resize(self, columns, rows):
        self.columns, self.rows = columns, rows
        fcntl.ioctl(self.master, termios.TIOCSWINSZ, struct.pack("HHHH", rows, columns, 0, 0))
        os.kill(self.process.pid, signal.SIGWINCH)

    def kill(self):
        if self.process.poll() is None:
            self.process.kill()
            self.process.wait(timeout=5)
        self.pump()


def rejected_login(name, port, key="wrong", extra=(), user=REMOTE_USER, sessions=0):
    result = run(ssh_args(port, name, key, extra, user=user), 15)
    debug = (work / f"{name}.debug.log").read_bytes()
    (work / f"{name}.stderr.log").write_bytes(result.stderr)
    require(name, result.returncode != 0 and b"Authentications that can continue: publickey" in debug and
            b"Permission denied (publickey)" in debug + result.stderr, "publickey-only authentication refusal, not transport failure")
    counts(sessions=sessions)


def poweroff():
    global guest, serial
    start = serial_log.stat().st_size
    serial.write(b"poweroff\n")
    serial.flush()
    wait_until(lambda: b"Powering off..." in serial_log.read_bytes()[start:], "orderly guest shutdown")
    code = guest.wait(timeout=30)
    serial.close()
    guest, serial = None, None
    require(f"boot{boot_number}.poweroff", code == 0, "QEMU exited after disk flush")


try:
    boot()
    # The account database is the sole key authority. The account and its key
    # are provisioned with the identity administration commands; the legacy
    # import is exercised separately below, never as an admission prerequisite.
    login_public = (work / "login.pub").read_text().strip()
    console("user provision")
    console("user add remote-admin")
    console(f'user key add remote-admin "{login_public}"', rb"SHA256:")
    console("user home remote-admin /home/user")
    invalid = status(listener="closed", settings="invalid")
    require("bootstrap.invalid-status", invalid.get("reason") is not None,
            "invalid startup retains running admin service and rejection reason")
    require("bootstrap.invalid-no-accepts", not scan(ports[0]) and not scan(ports[1]),
            "invalid startup exposes no SSH host key")
    config("port", "22")
    rejected = console("remote reload")
    require("bootstrap.corrupt-host-key-refused", b"exit status: 2" in rejected,
            "repairing policy does not overwrite corrupt host identity")
    status(listener="closed", settings="invalid")
    require("bootstrap.corrupt-no-accepts", not scan(ports[0]), "corrupt identity keeps listener closed")
    config("host-key", RECOVERED_HOST_KEY_PATH)
    reload_ok()
    initial = status(enabled="true", listener="listening", settings="configured",
                     sessions=0, source="system.remote")
    counts()  # A prior key scan can reach the newly opened listener after reload.
    identity = initial.get("fingerprint", "")
    require("bootstrap.recovered-identity", identity.startswith("SHA256:"),
            "explicit alternate identity recovers without restarting service")
    config("host-key", CORRUPT_HOST_KEY_PATH)
    retained = console("remote reload")
    require("bootstrap.corrupt-host-key-retained", b"exit status: 2" in retained and
            status(listener="listening").get("fingerprint") == identity,
            "corrupt original identity still rejects reload; applied identity remains active")
    config("host-key", RECOVERED_HOST_KEY_PATH)
    config("max-sessions", "4")
    config("handshake-timeout-ms", "60000")
    config("enabled", "true")
    reload_ok()
    status(enabled="true", listener="listening", bind="0.0.0.0:22")
    pin_identity(ports[0], identity, initial=True)
    rejected_login("auth.wrong-key", ports[0])
    rejected_login("auth.password-unavailable", ports[0], "login",
                   ("-o", "PreferredAuthentications=password", "-o", "PubkeyAuthentication=no", "-o", "NumberOfPasswordPrompts=0"))

    rejected_login("auth.wrong-user", ports[0], "login", user="user")

    result = ssh_exec(ports[0], "exec.uname", "uname")
    require("exec.uname-output", b"GoOS" in result.stdout, "native uname runs without a PTY")
    result = ssh_exec(ports[0], "exec.sequence", "echo one; echo two")
    require("exec.sequence-output", result.stdout == b"one\ntwo\n", "native sequence stdout is byte-exact")
    result = ssh_exec(ports[0], "exec.stderr", "cat /home/user/remote-missing-file", expected=2)
    require("exec.stderr-separated", not result.stdout and b"no such file or directory" in result.stderr,
            "native error reaches SSH extended stderr with command status")
    result = ssh_exec(ports[0], "exec.config", "config get system.shell.prompt", prompt_value=True)
    result_prompt = result.stdout
    require("exec.config-output", result_prompt == b"goos> \n", "the shell can read its prompt setting")
    console("config get system.remote.enabled", rb"CONFIG_GET_OK")
    result = ssh_exec(ports[0], "exec.config-admin-read-denied", "config get system.remote.enabled", expected=1)
    require("exec.config-admin-read-denied-reason", not result.stdout and b"config: no such setting" in result.stderr,
            "the shell cannot discover listener settings")
    result = ssh_exec(ports[0], "exec.config-write-denied", 'config set system.shell.prompt "REFUSED> "', expected=1)
    require("exec.config-write-denied-reason", not result.stdout and b"config: not permitted in this session" in result.stderr,
            "the shell cannot change its readable prompt setting")
    after = ssh_exec(ports[0], "exec.config-readback", "config get system.shell.prompt", prompt_value=True)
    require("exec.config-write-unchanged", after.stdout == result_prompt,
            "a fresh session reads the same prompt after the denied write")
    result = ssh_exec(ports[0], "exec.validation-fault-denied", "fault vfs", expected=1)
    require("exec.validation-fault-denied-reason", not result.stdout and b"fault: refused" in result.stderr,
            "the validation shell refuses a remote request to fault the VFS")
    ssh_exec(ports[0], "exec.validation-denial-followup", "uname")
    result = ssh_exec(ports[0], "exec.pipeline", "echo PIPE_OK | grep PIPE_OK")
    require("exec.pipeline-output", result.stdout == b"PIPE_OK\n", "native pipeline executes without terminal grants")
    result = ssh_exec(ports[0], "exec.stdin", "grep needle", input_data=b"other\nneedle\nlast\n")
    require("exec.stdin-output", result.stdout == b"needle\n", "SSH stdin and EOF reach the native stream reader")
    result = ssh_exec(ports[0], "exec.binary-stdin", "wc -c", input_data=b"\x00\xffA\r\nB")
    require("exec.binary-stdin-count", result.stdout.strip() == b"6", "non-PTY input preserves binary bytes")
    ssh_exec(ports[0], "exec.syntax", "echo 'unterminated", expected=2)
    result = ssh_exec(ports[0], "exec.background", "echo MUST_NOT_RUN; sleep 1 &", expected=2)
    require("exec.background-no-side-effects", not result.stdout,
            "whole one-shot command rejects background syntax before executing its sequence")
    result = ssh_exec(ports[0], "exec.literal-ampersand", "echo 'a&b'")
    require("exec.literal-ampersand-output", result.stdout == b"a&b\n", "quoted ampersand is argument data")

    for command, wanted in (("head -n 1 /home/user/admin-lines.txt", b"one\n"),
                            ("tail -n 1 /home/user/admin-lines.txt", b"three\n"),
                            ("grep -i TWO /home/user/admin-lines.txt", b"two\n"),
                            ("wc -l /home/user/admin-lines.txt", b"3")):
        name = command.split()[0]
        result = ssh_exec(ports[0], "admin." + name, command)
        require("admin." + name + ".output", result.stdout.strip() == wanted.strip(), "bounded native file command")
    result = ssh_exec(ports[0], "admin.find", "find /home/user -name admin-lines.txt")
    require("admin.find-output", b"/home/user/admin-lines.txt\n" in result.stdout, "bounded traversal matches exact basename")
    result = ssh_exec(ports[0], "admin.hexdump", "hexdump /home/user/admin-bytes.bin")
    require("admin.hexdump-output", b"00 01 41 42 43 ff" in result.stdout and b"ABC" in result.stdout,
            "fixed binary hex and printable ASCII rows")
    before_hostname = console("hostname")
    require("admin.hostname-precondition", b"exit status:" not in before_hostname and b"remote-test" not in before_hostname,
            "local hostname is readable and differs from the proposed value")
    result = ssh_exec(ports[0], "admin.hostname-denied", "hostname remote-test", expected=2)
    require("admin.hostname-denied-reason", not result.stdout and b"hostname configuration session unavailable" in result.stderr,
            "remote allowlist withholds the hostname grant; the command fails closed, not a transport error")
    before_reload = status(listener="listening")
    result = ssh_exec(ports[0], "admin.remote-denied", "remote reload", expected=2)
    require("admin.remote-denied-reason", not result.stdout and b"remote service unavailable" in result.stderr,
            "remote allowlist withholds the remote admin grant; no reload is attempted")
    status(listener="listening", generation=before_reload["generation"], fingerprint=before_reload["fingerprint"])
    for command, diagnostic in (
        ("group add remote-forbidden", b"identity service unavailable"),
        (f"migrate remote-forbidden /home/user {AUTHORIZED_KEYS_PATH}", b"identity service unavailable"),
        ("net status", b"network service unavailable"),
        ("resolve flush", b"resolver service unavailable"),
        ("fsck-fat --check auto", b"exclusive block slice unavailable"),
    ):
        name = command.split()[0]
        denied = ssh_exec(ports[0], f"admin.{name}-denied", command, expected=2)
        require(f"admin.{name}-denied-reason", not denied.stdout and diagnostic in denied.stderr,
                "the installed command ran without its administrative capability")
    groups = console("group list")
    require("admin.group-unchanged", b"remote-forbidden" not in groups and b"exit status:" not in groups,
            "local group listing succeeds and the denied command created no group")
    accounts = console("user list")
    require("admin.migrate-unchanged", b"remote-forbidden" not in accounts and b"exit status:" not in accounts,
            "local account listing succeeds and the denied migration created no account")
    after_hostname = console("hostname")
    require("admin.hostname-unchanged", b"exit status:" not in after_hostname and b"remote-test" not in after_hostname,
            "the denied remote mutation did not change the hostname")
    local_net = console("net status")
    require("admin.local-network-status", b"net0:" in local_net and b"exit status:" not in local_net,
            "the local console retains network administration")
    local_flush = console("resolve flush")
    require("admin.local-resolver-flush", b"cache flushed" in local_flush and b"exit status:" not in local_flush,
            "the local console retains resolver administration")
    console("hostname remote-test")
    result = console("hostname")
    require("admin.hostname-output", b"remote-test" in result, "typed hostname durable mutation via the local console")
    result = ssh_exec(ports[0], "admin.date", "date")
    require("admin.date-output", re.fullmatch(rb"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]+)?Z\n", result.stdout) is not None,
            "realtime UTC has an unambiguous format")

    second_public = (work / "second.pub").read_text().strip()
    second_fingerprint = identity_fingerprint(work / "second.pub")
    for action, command in (("list", "remote keys"), ("add", f'remote key add "{second_public}"'),
                            ("remove", f"remote key remove {second_fingerprint}")):
        retired_reply = console(command)
        require(f"keys.retired.{action}",
                b"remote key management is retired" in retired_reply and b"exit status: 2" in retired_reply,
                "local legacy command fails with the migration diagnostic")
    # Identity administration is local-only: the remote account must not run
    # the user command. The console performs the mutation; SSH is denied.
    result = ssh_exec(ports[0], "keys.add-denied", f'user key add remote-admin "{second_public}"', expected=2)
    require("keys.add-denied-reason", not result.stdout and b"identity service unavailable" in result.stderr,
            "remote allowlist withholds identity administration")
    result = console("user show remote-admin")
    require("keys.add-denied-unchanged", b" yes 1" in result, "denied remote key add leaves the account key set unchanged")
    console(f'user key add remote-admin "{second_public}"')
    result = console("user show remote-admin")
    require("keys.list-added", b" yes 2" in result,
            "identity-backed key count reflects the added key")
    result = ssh_exec(ports[0], "keys.authenticate-added", "uname", key="second")
    require("keys.add-effective", b"GoOS" in result.stdout, "added identity key authenticates without a reload")
    duplicate = console(f'user key add remote-admin "{second_public}"')
    require("keys.duplicate-refused", b"already exists" in duplicate and b"exit status: 2" in duplicate,
            "duplicate key add returns the identity store error")
    malformed = console('user key add remote-admin "ssh-ed25519 invalid"')
    require("keys.malformed-refused", b"usage: user" in malformed.lower() and b"exit status: 2" in malformed,
            "malformed key add returns a usage error")
    result = console("user show remote-admin")
    require("keys.bad-add-retains-policy", b" yes 2" in result,
            "duplicate and bad keys leave the committed key set unchanged")
    retained = Terminal(ports[0], "keys.retained-session", key="second")
    retained.wait(PROMPT)
    counts(sessions=1)
    console(f"user key remove remote-admin {second_fingerprint}")
    rejected_login("keys.removed-authentication", ports[0], key="second", sessions=1)
    body = retained.command("echo RETAINED_SESSION_OK")
    require("keys.revoked-session-retains-admission", re.search(rb"(?:^|\n)RETAINED_SESSION_OK\r?\n", body) is not None,
            "revocation denies new admissions and preserves the existing session")
    retained.send(b"\x04")
    wait_until(lambda: retained.process.poll() is not None, "revoked-key session exits on EOF")
    counts()
    result = console("user show remote-admin")
    require("keys.removed-not-listed", b" yes 1" in result,
            "removed identity key is no longer committed")

    result = ssh_exec(ports[0], "log.newest", "log -n 5")
    require("log.newest-count", len(log_records(result.stdout)) == 5, "newest five retained records")
    result = ssh_exec(ports[0], "log.level", "log -n 20 --level warn")
    records = log_records(result.stdout)
    require("log.level-filter", bool(records) and all(level == b"WARN " for level, _, _ in records),
            "exact structured warn filtering")
    result = ssh_exec(ports[0], "log.combined", "log -n 2 --level info --component remoted")
    records = log_records(result.stdout)
    require("log.combined-filter", len(records) == 2 and all(level == b"INFO " and component == b"remoted"
            for level, component, _ in records), "newest-N after exact level and component filtering")
    result = ssh_exec(ports[0], "log.newest-order",
                      "log --level info --component remoted; echo LOG_SPLIT; log -n 2 --level info --component remoted")
    parts = result.stdout.split(b"LOG_SPLIT\n")
    require("log.snapshot-separator", len(parts) == 2, "two filtered reads within one SSH execution")
    all_records, newest_records = map(log_records, parts)
    require("log.newest-identity-and-order", len(all_records) >= 2 and newest_records == all_records[-2:],
            "newest matching records retain their chronological identity and order without intervening admissions")

    session = Terminal(ports[0], "primary-shell")
    session.wait(PROMPT)
    require("auth.good-key", session.process.poll() is None, "OpenSSH public-key login opens native shell")
    require("terminal.prompt-column-zero", b"\r\ngoos> " in session.stdout,
            "cooked prompt starts at column zero after CRLF")
    debug = (work / "primary-shell.debug.log").read_bytes()
    for name, pattern in (("kex", b"kex: algorithm: curve25519-sha256"),
                          ("host-key", b"kex: host key algorithm: ssh-ed25519"),
                          ("cipher", b"cipher: aes128-gcm@openssh.com")):
        require(f"negotiation.{name}", pattern in debug, "OpenSSH debug records selected minimal algorithm")
    body = session.command("echo REMOTE_STDOUT_OK")
    require("shell.stdout", re.search(rb"(?:^|\n)REMOTE_STDOUT_OK\r?\n", body) is not None,
            "native command output, not command echo")
    require("terminal.stdout-column-zero", b"\r\nREMOTE_STDOUT_OK\r\n" in body and b"\r\ngoos> " in body,
            "cooked command output and following prompt start at column zero")
    error = session.command("cat /home/user/remote-missing-file")
    require("shell.stderr", re.search(rb"(?:^|\n)cat: /home/user/remote-missing-file: no such file or directory\r?\n", error) is not None,
            "native stderr reaches the shared PTY stream, like local terminal jobs")
    require("terminal.stderr-column-zero", b"\r\ncat: /home/user/remote-missing-file: no such file or directory\r\n" in error,
            "cooked diagnostics start at column zero")
    log_output = session.command("log")
    records = list(re.finditer(rb"\[20[0-9]{2}-[0-9]{2}-[0-9]{2}T[0-9:.]+Z\]", log_output))
    require("terminal.log-column-zero", len(records) > 0 and all(
            record.start() >= 2 and log_output[record.start()-2:record.start()] == b"\r\n"
            for record in records), "system log records start at column zero")
    start = len(session.stdout)
    session.send(b"log -n 0 -f --component remoted\n")
    session.wait(rb"log -n 0 -f --component remoted", start)
    time.sleep(0.5)
    session.pump()
    idle_start = len(session.stdout)
    time.sleep(0.5)
    session.pump()
    require("log.follow-idle", len(session.stdout) == idle_start and session.process.poll() is None,
            "follower stays quiet with no new matching record")
    trigger_time = time.monotonic()
    console("remote reload")
    session.wait(rb"remoted\[[0-9]+\]: remote listener active", idle_start, 30)
    require("log.follow-wake", time.monotonic() - trigger_time < 30,
            "second SSH session wakes the event-driven follower")
    session.pump()
    second_event_start = len(session.stdout)
    console("remote reload")
    session.wait(rb"remoted\[[0-9]+\]: remote listener active", second_event_start, 30)
    session.pump()
    require("log.follow-continues", re.search(PROMPT, session.stdout[start:]) is None,
            "follower stays active through a second append instead of returning after its first event")
    cancel_start = len(session.stdout)
    session.send(b"\x03")
    session.wait(PROMPT, cancel_start)
    require("log.follow-interrupt", b"FOLLOW_STOPPED_OK" in session.command("echo FOLLOW_STOPPED_OK"),
            "Ctrl-C stops the builtin and restores the remote prompt")
    start = len(session.stdout)
    session.send(b"sleep 60\n")
    session.wait(rb"sleep 60", start)
    interrupted = wait_until(running_sleep, "remote foreground sleep process appears")
    session.send(b"\x03")
    session.wait(PROMPT, start)
    wait_until(lambda: not (interrupted & inventory().keys()), "interrupted foreground process reaped")
    require("terminal.ctrl-c", b"SLEEP_PROCESS_OK" not in session.stdout and session.process.poll() is None,
            "observed foreground process interrupted and reaped; authenticated shell remains usable")
    require("terminal.after-interrupt", b"AFTER_INTERRUPT_OK" in session.command("echo AFTER_INTERRUPT_OK"),
            "fresh command completes after interrupt")

    start = len(session.stdout)
    session.send(b"gview /home/user/remote-view.txt\n")
    session.wait(rb"\x1b\[24;1H", start)
    session.wait(rb"(?<!G)G{80}(?!G)", start)
    require("terminal.raw-initial-geometry", True, "viewer status on row24 and 80-column body from actual 80x24 PTY")
    viewer_pids = {pid for pid, name in inventory().items() if name.rsplit("/", 1)[-1] == "gview"}
    require("terminal.raw-viewer-process", len(viewer_pids) == 1, "one running foreground viewer")
    start = len(session.stdout)
    session.resize(120, 40)
    session.wait(rb"\x1b\[40;1H", start)
    session.wait(rb"(?<!G)G{120}(?!G)", start)
    require("terminal.raw-live-window-change", viewer_pids <= inventory().keys(),
            "same running viewer redraws at 120x40 without input or restart")
    start = len(session.stdout)
    session.resize(100, 30)
    session.wait(rb"\x1b\[30;1H", start)
    session.wait(rb"(?<!G)G{100}(?!G)", start)
    require("terminal.raw-newest-window-change", viewer_pids <= inventory().keys(),
            "same viewer applies the newest sequence at 100x30")
    session.send(b"\x1b[21~")  # F10 quits the raw application.
    session.wait(PROMPT, start)
    require("terminal.raw-exit", b"RAW_EXIT_OK" in session.command("echo RAW_EXIT_OK"),
            "raw viewer returned control to its own shell")
    # The file manager may run, but its account must not get a launch handle.
    session.command("cd /home/user/sftp-second-root")
    start = len(session.stdout)
    session.send(b"gfm\n")
    session.wait(rb"second-root-marker", start)
    start = len(session.stdout)
    session.send(b"\x1b[H\x1b[B\x1b[13~")  # Select the only file and request F3.
    session.wait(rb"Cannot start gview: permission denied", start)
    require("terminal.nested-launch-denied", not any(name.rsplit("/", 1)[-1] == "gview" for name in inventory().values()),
            "the remote file manager did not start a child")
    start = len(session.stdout)
    session.send(b"\x1b[21~")
    session.wait(PROMPT, start)
    session.command("cd /home/user")
    # A Linux program on the remote PTY has a terminal of its own: the
    # window change reaches it as TIOCGWINSZ and SIGWINCH (ADR 0206).
    start = len(session.stdout)
    session.send(b"/system/linux/tty-probe winch\n")
    session.wait(rb"size 30 100", start)
    session.resize(132, 50)
    session.wait(rb"winch 50 132", start)
    session.wait(PROMPT, start)
    require("terminal.linux-window-change", True,
            "a Linux program on the remote PTY saw the 100x30 size, then SIGWINCH and 132x50")
    session.resize(100, 30)
    start = len(session.stdout)
    session.send(b"\x04")
    wait_until(lambda: session.process.poll() is not None, "Ctrl-D disconnects shell")
    counts()
    require("terminal.ctrl-d-cleanup", session.process.returncode == 0, "EOF disconnect cleanly exited and reaped authenticated session")

    local_start = serial_log.stat().st_size
    serial.write(b"log -n 0 -f --component remoted\n")
    serial.flush()
    time.sleep(0.5)
    local_idle = serial_log.stat().st_size
    time.sleep(0.5)
    require("log.local-follow-idle", serial_log.stat().st_size == local_idle,
            "local follower emits nothing while idle")
    result = run([*ssh_args(ports[0], "log.local-trigger", extra=("-T",)), "uname"], 30)
    (work / "log.local-trigger.stderr.log").write_bytes(result.stderr)
    require("log.local-trigger", result.returncode == 0 and b"GoOS" in result.stdout,
            "an allowed ordinary SSH command appends a structured remoted connection event")
    admitted_event = rb"remoted\[[0-9]+\]: remote connection admitted worker=([0-9]+)\r?\n"
    first_event = wait_until(lambda: re.search(admitted_event, serial_log.read_bytes()[local_idle:]),
                             "local follower wakes for SSH-generated event", 10)
    second_event_start = serial_log.stat().st_size
    result = run([*ssh_args(ports[0], "log.local-second-trigger", extra=("-T",)), "uname"], 30)
    (work / "log.local-second-trigger.stderr.log").write_bytes(result.stderr)
    require("log.local-second-trigger", result.returncode == 0 and b"GoOS" in result.stdout,
            "second ordinary SSH connection appends a distinct event for the same local follower")
    second_event = wait_until(lambda: re.search(admitted_event, serial_log.read_bytes()[second_event_start:]),
                              "local follower stays active through its second event", 10)
    require("log.local-follow-distinct-workers", first_event[1] != second_event[1],
            "the two fresh records identify distinct worker lifetimes")
    require("log.local-follow-continues", re.search(PROMPT, serial_log.read_bytes()[local_start:]) is None,
            "local follower has not returned before cancellation")
    local_cancel_start = serial_log.stat().st_size
    serial.write(b"\x03")
    serial.flush()
    wait_until(lambda: re.search(PROMPT, serial_log.read_bytes()[local_cancel_start:]), "local follow Ctrl-C returns prompt", 10)
    require("log.local-follow-interrupt", b"LOCAL_FOLLOW_STOPPED_OK" in console("echo LOCAL_FOLLOW_STOPPED_OK"),
            "local shell stays usable after cancelling follow")
    counts()

    rekey = Terminal(ports[0], "reload-rekey", extra=("-o", "RekeyLimit=1K"))
    rekey.wait(PROMPT)
    rekey_pid = rekey.process.pid
    config("idle-timeout-sec", "60")
    reload_ok()
    rekey_debug = work / "reload-rekey.debug.log"
    rekey_offset = rekey_debug.stat().st_size
    body = rekey.command(f"cat {REKEY_OUTPUT_PATH}")
    require("reload.rekey-controlled-output", re.search(rb"(?:^|\n)R{2048}\r?\n", body) is not None,
            "bounded post-reload output crosses client rekey threshold")
    wait_until(lambda: b"SSH2_MSG_NEWKEYS received" in rekey_debug.read_bytes()[rekey_offset:],
               "OpenSSH completes post-reload rekey", 30)
    require("reload.rekey-openssh", True, "client records completed post-reload key exchange")
    require("reload.rekey-same-connection", rekey.process.pid == rekey_pid and rekey.process.poll() is None and
            b"REKEY_AFTER_RELOAD_OK" in rekey.command("echo REKEY_AFTER_RELOAD_OK"),
            "fresh command completes after rekey on the original SSH connection")
    rekey.send(b"\x04")
    wait_until(lambda: rekey.process.poll() is not None, "rekey shell EOF disconnect")
    counts()

    for name in ("exec-malformed", "exec-oversized", "pty-exec", "second-exec", "exec-shell", "exec-pty",
                 "subsystem", "env", "auth-agent-req@openssh.com", "x11-req", "second-session", "direct-tcpip", "tcpip-forward"):
        result = run([work / "requests", f"127.0.0.1:{ports[0]}", work / "login", known, "goos-remote-test", REMOTE_USER, name], 20)
        (work / f"forbidden-{name}.log").write_bytes(result.stdout + result.stderr)
        require(f"forbidden.{name}", result.returncode == 0 and f"REJECT {name}\n".encode() in result.stdout,
                "explicit negative SSH reply/channel-open failure")
        counts()  # Reaping is proved before the next independent connection.

    # Native SFTP. The subsystem stays refused while disabled, as probed above.
    probe = run([work / "requests", f"127.0.0.1:{ports[0]}", work / "login", known, "goos-remote-test", REMOTE_USER, "subsystem"], 20)
    require("sftp.disabled-refused", probe.returncode == 0, "disabled SFTP gets an explicit channel failure")
    counts()
    config("sftp-enabled", "true")
    reload_ok()
    status(sftp="true", **{"sftp-root": "account-home"})
    for name in ("subsystem-unknown", "pty-subsystem", "exec-subsystem", "subsystem-shell", "subsystem-exec", "subsystem-pty", "subsystem-second"):
        result = run([work / "requests", f"127.0.0.1:{ports[0]}", work / "login", known, "goos-remote-test", REMOTE_USER, name], 30)
        (work / f"sftp-{name}.log").write_bytes(result.stdout + result.stderr)
        require(f"sftp.mode.{name}", result.returncode == 0, "one execution mode per connection")
        counts()
    # Files for transfer, from the host's own random source.
    local = work / "sftp-local"
    local.mkdir()
    fetched = work / "sftp-fetched"
    fetched.mkdir()
    long_name = "L" * 200 + ".bin"
    utf8_name = "файл-данные-é.bin"
    samples = {"sftp-zero.bin": b"", "sftp-block.bin": os.urandom(3 * 32768 + 123),
               "sftp-persist.bin": os.urandom((1 << 20) + 4097), long_name: os.urandom(5000), utf8_name: os.urandom(70000)}
    for filename, content in samples.items():
        (local / filename).write_bytes(content)
    commands = ["pwd", "ls", "mkdir sftp-archive", "cd sftp-archive", "pwd", "cd .."]
    for filename in samples:
        commands.append(f'put "{local / filename}" "{filename}"')
    for filename in samples:
        commands.append(f'get "{filename}" "{fetched / filename}"')
    # OpenSSH has no stat command; ls -l asks for a name's attributes.
    commands += ['ls -l sftp-block.bin', 'rename sftp-block.bin sftp-archive/moved.bin', 'ls -l sftp-archive/moved.bin',
                 'rm sftp-archive/moved.bin', 'rmdir sftp-archive', 'ls -1 sftp-many', 'rm sftp-zero.bin', f'rm "{long_name}"', f'rm "{utf8_name}"']
    result = sftp_batch(ports[0], "sftp.workflow", commands)
    require("sftp.stat", f"{32768 * 3 + 123}".encode() in result.stdout and b"-rw-r--r--" in result.stdout,
            "ls -l reports the size and synthetic mode from the server's attributes")
    require("sftp.pwd", b"Remote working directory: /\n" in result.stdout, "the configured root is presented as /")
    require("sftp.pwd-subdirectory", b"Remote working directory: /sftp-archive\n" in result.stdout, "client directories stay relative to /")
    for filename, content in samples.items():
        require(f"sftp.sha256.{len(content)}", sha256(fetched / filename) == hashlib.sha256(content).hexdigest(),
                f"{len(content)} bytes round-trip to the same SHA-256")
    listed = [line for line in result.stdout.split(b"\n") if line.startswith(b"sftp-many/entry-") or line.startswith(b"entry-")]
    require("sftp.directory-pagination", len(listed) == SFTP_MANY, f"all {SFTP_MANY} long names, {len(listed)} listed")
    # A rekey in the middle of the byte stream leaves the stream exact.
    rekey_name = "sftp-rekey.bin"
    rekey_back = fetched / "rekeyed.bin"
    samples_rekey = os.urandom(600000)
    (local / rekey_name).write_bytes(samples_rekey)
    sftp_batch(ports[0], "sftp.rekey", [f'put "{local / rekey_name}" {rekey_name}', f'get {rekey_name} "{rekey_back}"', f"rm {rekey_name}"],
               extra=("-o", "RekeyLimit=128K"))
    require("sftp.rekey-exact", sha256(rekey_back) == hashlib.sha256(samples_rekey).hexdigest(), "SSH rekeys during transfer preserve SHA-256")
    # Security: a root's edge, protected objects, and the root itself.
    result = sftp_batch(ports[0], "sftp.security", [
        "-ls /system", "-ls /state", "-ls /bootstrap", "-ls ../..", "-ls /../../state",
        f'-get /../../state/config "{fetched / "escaped"}"', f'-get ../../../state/security/ssh/recovered_host_ed25519_key "{fetched / "key"}"',
        f'-get {RECOVERED_HOST_KEY_PATH} "{fetched / "key2"}"',
        "-rmdir /", "-rename / /x", "-symlink admin-lines.txt link", "-chmod 777 admin-lines.txt", "-chown 0 admin-lines.txt"])
    require("sftp.security-no-escape", not any((fetched / name).exists() for name in ("escaped", "key", "key2")),
            "paths above the root reach no file above it")
    require("sftp.security-root-listing", b"/home/user" not in result.stdout + result.stderr, "the client never sees the host-side prefix")
    for command in ("rmdir /",):
        require("sftp.security-denied." + command.split()[0], sftp_failed(result, "-" + command, "denied"), f"{command}: permission denied")
    require("sftp.security-unsupported", sftp_failed(result, "-symlink admin-lines.txt link", "unsupported") and
            sftp_failed(result, "-chmod 777 admin-lines.txt", "unsupported"), "symlink and chmod are refused as unsupported")
    require("sftp.ownership-denied", sftp_failed(result, "-chown 0 admin-lines.txt", "denied"),
            "ownership is denied without the metadata-admin authority")
    # M5-F03: after cutover the legacy authorized_keys file inside the account
    # home is ordinary account data. Absent, malformed or legacy-only content
    # never blocks a reload, never changes an account key, and authorizes no one.
    sftp_batch(ports[0], "sftp.legacy-absent", ["rm remote-keys/authorized_keys"])
    reload_ok()
    ssh_exec(ports[0], "sftp.legacy-absent-login", "uname")
    sftp_batch(ports[0], "sftp.legacy-malformed", [f'put "{local / "sftp-persist.bin"}" remote-keys/authorized_keys'])
    reload_ok()
    ssh_exec(ports[0], "sftp.legacy-malformed-login", "uname")
    sftp_batch(ports[0], "sftp.legacy-only", [f'put "{work / "second.pub"}" remote-keys/authorized_keys'])
    reload_ok()
    result = console("user show remote-admin")
    require("sftp.legacy-only-keys-unchanged", b" yes 1" in result,
            "a key written only to the legacy file is not an account key")
    rejected_login("sftp.legacy-only-key-refused", ports[0], key="second")
    config("authorized-keys", "not-an-absolute-path")
    config("user", '"invalid legacy username"')
    config("sftp-root", "/state/invalid-legacy-root")
    reload_ok()
    ssh_exec(ports[0], "sftp.legacy-setting-ignored", "uname")
    require("sftp.legacy-setting-host-identity", status(listener="listening").get("fingerprint") == identity,
            "a stale key-file setting does not affect the listener or its host identity")
    config("authorized-keys", AUTHORIZED_KEYS_PATH)
    sftp_batch(ports[0], "sftp.legacy-restore", [f'put "{work / "login.pub"}" remote-keys/authorized_keys'])
    ssh_exec(ports[0], "sftp.login-still-works", "uname")

    migration_command = "migrate migrated /home/migrated /home/user/remote-keys/migration_keys"
    rejected_login("migration.before-import", ports[0], key="migration", user="migrated")
    conflict = console("migrate remote-admin /home/migrated /home/user/remote-keys/migration_keys", rb"MIGRATE_EXISTS_OK")
    require("migration.conflict-not-committed", b"MIGRATE_OK" not in conflict and b" yes 1" in console("user show remote-admin"),
            "name conflict leaves the existing account unchanged")
    rejected_login("migration.conflict-key-refused", ports[0], key="migration")
    console(migration_command, rb"MIGRATE_OK")
    imported = run([*ssh_args(ports[0], "migration.imported", key="migration", extra=("-T",), user="migrated"), "uname"], 30)
    require("migration.imported-login", imported.returncode == 0 and b"GoOS" in imported.stdout,
            "explicitly imported key runs an ordinary command")
    counts()
    migration_fingerprint = identity_fingerprint(work / "migration.pub")
    console(f"user key remove migrated {migration_fingerprint}")
    rejected_login("migration.revoked", ports[0], key="migration", user="migrated")
    # A handle dies with its session and means nothing to the next one.
    opened = run([work / "requests", f"127.0.0.1:{ports[0]}", work / "login", known, "goos-remote-test", REMOTE_USER, "stale-open"], 30)
    require("sftp.stale-open", opened.returncode == 0 and len(opened.stdout.strip()) == 32, "a live handle in one session")
    counts()
    stale = run([work / "requests", f"127.0.0.1:{ports[0]}", work / "login", known, "goos-remote-test", REMOTE_USER, "stale-read-" + opened.stdout.strip().decode()], 30)
    (work / "sftp-stale.log").write_bytes(stale.stdout + stale.stderr)
    require("sftp.stale-refused", stale.returncode == 0 and b"REJECT stale-handle" in stale.stdout, "a closed session's handle fails in a new one")
    counts()
    # An interactive client: a reload changes new sessions, never an open one.
    interactive = subprocess.Popen(sftp_args(ports[0], "sftp.interactive"), stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    children.append(interactive)
    interactive.stdin.write(b"pwd\n")
    interactive.stdin.flush()
    counts(sessions=1)
    console("user home remote-admin /home/user/sftp-second-root", rb"SHELL_EXEC_OK")
    reload_ok()
    result = sftp_batch(ports[0], "sftp.new-root", ["ls -1", "-get /../admin-lines.txt " + str(fetched / "above-new-root")], sessions=1)
    require("sftp.reload-new-root", b"second-root-marker" in result.stdout and not (fetched / "above-new-root").exists(),
            "a new session after reload gets the new root, and only it")
    interactive_out, interactive_err = interactive.communicate(b"ls -1 admin-lines.txt\nbye\n", timeout=120)
    (work / "sftp.interactive.stdout.log").write_bytes(interactive_out)
    (work / "sftp.interactive.stderr.log").write_bytes(interactive_err)
    require("sftp.reload-existing-root", interactive.returncode == 0 and b"admin-lines.txt" in interactive_out,
            "a session open across the reload keeps the root it was admitted with")
    counts()
    def require_home_denial(name, path):
        marker = b"remote session admission refused result=5"
        query = "log --component remoted-worker"
        changed = console(f"user home remote-admin {path}", rb"SHELL_EXEC_OK")
        require(name + ".home-set", b"exit status:" not in changed, "the local administrator changed the test account's home")
        previous = console(query).count(marker)
        result = run(sftp_args(ports[0], name, ("-b", "/dev/null")), 60)
        (work / f"{name}.stderr.log").write_bytes(result.stderr)
        require(name, result.returncode != 0 and b"Authenticated to " in result.stderr,
                "SSH verified the key before PID 1 refused the unsafe home")
        counts()
        require(name + ".admission-denial", console(query).count(marker) > previous,
                "PID 1 returned PermissionDenied rather than losing the transport")

    require_home_denial("sftp.missing-root", "/home/user/sftp-missing-root")
    require_home_denial("sftp.root-outside-home", "/state/x")
    console("user home remote-admin /home/user", rb"SHELL_EXEC_OK")
    reload_ok()
    # A killed client leaves nothing behind, and a process with no peer exits.
    transfer = subprocess.Popen(sftp_args(ports[0], "sftp.abrupt"), stdin=subprocess.PIPE, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    children.append(transfer)
    transfer.stdin.write(f'put "{local / "sftp-persist.bin"}" sftp-abrupt.bin\n'.encode())
    transfer.stdin.flush()
    wait_until(running_sftpd, "sftpd running during transfer", 60)
    transfer.kill()
    transfer.wait(timeout=5)
    counts()
    wait_until(lambda: not running_sftpd(), "disconnected sftpd reaped", 30)
    require("sftp.disconnect-reaped", True, "PID 1 reaps sftpd and releases its session when the client dies")
    sftp_batch(ports[0], "sftp.after-disconnect", ["-rm sftp-abrupt.bin", "pwd"])
    # The worker owns no filesystem authority while it relays a session.
    records = console("log -n 200 --component sftpd")
    require("sftp.counters", b"sftp session closed" in records and b"uploaded=" in records and b"dir-batches=" in records,
            "the service logs bounded counters, and no content")

    # A dead worker takes its sftpd along, and the capacity comes back.
    refused = console("fault remote-worker")
    require("sftp.worker-fault-needs-session", b"fault: refused" in refused and b"REMOTE_WORKER_FAULT_INJECTED" not in refused,
            "the fault names a running SFTP session and touches nothing without one")
    worker_fault_err = (work / "sftp.worker-fault.stderr.log").open("wb")
    victim = subprocess.Popen(sftp_args(ports[0], "sftp.worker-fault"), stdin=subprocess.PIPE, stdout=subprocess.DEVNULL, stderr=worker_fault_err)
    children.append(victim)
    victim.stdin.write(f'put "{local / "sftp-persist.bin"}" sftp-worker-fault.bin\n'.encode())
    victim.stdin.flush()
    wait_until(running_sftpd, "sftpd running before the worker fault", 60)
    counts(sessions=1)
    console("fault remote-worker", rb"REMOTE_WORKER_FAULT_INJECTED")
    wait_until(lambda: victim.poll() is not None, "client disconnected after the worker died", 60)
    worker_fault_err.close()
    require("sftp.worker-fault-client", True, f"client exited with status {victim.returncode}")
    counts()
    require("sftp.worker-fault-reaped", not running_sftpd(), "no sftpd outlives its worker")
    released = console("log -n 8 --component vfs")
    require("sftp.worker-fault-released", b"rooted session closed open-files=1" in released,
            "the VFS closed the rooted session and the file it held open during the upload")
    worker_back = fetched / "after-worker-fault.bin"
    result = ssh_exec(ports[0], "sftp.worker-fault-ssh", "uname")
    require("sftp.worker-fault-ssh-output", b"GoOS" in result.stdout, "a new SSH session is admitted")
    sftp_batch(ports[0], "sftp.worker-fault-after", ["-rm sftp-worker-fault.bin", f'put "{local / rekey_name}" sftp-after-worker.bin',
                                                     f'get sftp-after-worker.bin "{worker_back}"', "rm sftp-after-worker.bin"])
    require("sftp.worker-fault-transfer", sha256(worker_back) == sha256(local / rekey_name), "a new SFTP transfer keeps its SHA-256")

    # A dead VFS ends the SFTP session in bounded time. The SSH channel closes
    # properly, and everything works again once the VFS has restarted.
    opened = run([work / "requests", f"127.0.0.1:{ports[0]}", work / "login", known, "goos-remote-test", REMOTE_USER, "stale-open"], 30)
    require("sftp.vfs-fault-handle", opened.returncode == 0, "a handle from before the fault")
    counts()
    vfs_fault_err = work / "sftp.vfs-fault.stderr.log"
    vfs_fault_err_file = vfs_fault_err.open("wb")
    victim = subprocess.Popen(sftp_args(ports[0], "sftp.vfs-fault"), stdin=subprocess.PIPE, stdout=subprocess.DEVNULL, stderr=vfs_fault_err_file)
    children.append(victim)
    victim.stdin.write(f'put "{local / "sftp-persist.bin"}" sftp-vfs-fault.bin\n'.encode())
    victim.stdin.flush()
    wait_until(running_sftpd, "sftpd running before the VFS fault", 60)
    counts(sessions=1)
    fault_time = time.monotonic()
    # Restart messages follow the prompt, so wait for them rather than for it.
    fault_start = serial_log.stat().st_size
    serial.write(b"fault vfs\n")
    serial.flush()
    wait_until(lambda: b"VFS_FAULT_INJECTED" in serial_log.read_bytes()[fault_start:], "VFS fault delivered", 30)
    wait_until(lambda: victim.poll() is not None, "client disconnected after the VFS died", 60)
    vfs_fault_err_file.close()
    require("sftp.vfs-fault-bounded", time.monotonic() - fault_time < 60, f"session ended after {time.monotonic() - fault_time:.1f} s, status {victim.returncode}")
    closed = vfs_fault_err.read_bytes()
    require("sftp.vfs-fault-clean-close", b"rcvd close" in closed and b"closed by remote host" not in closed,
            "the worker closed the SSH channel rather than losing the connection")
    wait_until(lambda: all(marker in serial_log.read_bytes()[fault_start:] for marker in
                           (b"VFS_RESTARTED_OK", b"SYSTEM_REATTACHED_OK", b"SERVICE_FROM_DISK_OK remoted",
                            b"SERVICE_FROM_DISK_OK identityd", b"LOG_SESSION_RENEWED_OK")),
               "normal restart path completes", 90)
    def remote_listening():
        return re.search(rb"service=running[^\r\n]*listener=listening", console("remote status"))
    wait_until(remote_listening, "remote service back after the VFS restart", 90)
    counts()
    require("sftp.vfs-fault-reaped", not running_sftpd(), "PID 1 reaped sftpd")
    require("sftp.vfs-fault-identity", status(listener="listening").get("fingerprint") == identity, "host identity unchanged by the restart")
    result = ssh_exec(ports[0], "sftp.vfs-fault-ssh", "uname")
    require("sftp.vfs-fault-ssh-output", b"GoOS" in result.stdout, "a fresh SSH session works")
    denied = ssh_exec(ports[0], "sftp.vfs-fault-scope", "cat /state/config", expected=2)
    require("sftp.vfs-fault-scope-denied", not denied.stdout and b"cat: /state/config: permission denied" in denied.stderr,
            "a fresh account session after VFS restart still cannot read protected state")
    stale = run([work / "requests", f"127.0.0.1:{ports[0]}", work / "login", known, "goos-remote-test", REMOTE_USER, "stale-read-" + opened.stdout.strip().decode()], 30)
    (work / "sftp-vfs-stale.log").write_bytes(stale.stdout + stale.stderr)
    require("sftp.vfs-fault-stale-refused", stale.returncode == 0 and b"REJECT stale-handle" in stale.stdout,
            "no handle from before the restart is valid after it")
    counts()
    vfs_back = fetched / "after-vfs-fault.bin"
    sftp_batch(ports[0], "sftp.vfs-fault-after", ["-rm sftp-vfs-fault.bin", f'put "{local / rekey_name}" sftp-after-vfs.bin',
                                                  f'get sftp-after-vfs.bin "{vfs_back}"', "rm sftp-after-vfs.bin"])
    require("sftp.vfs-fault-transfer", sha256(vfs_back) == sha256(local / rekey_name), "a fresh transfer after recovery keeps its SHA-256")

    occupied = []
    # Authenticate each connection before the next handshake; all four shells
    # remain open together. Pending-handshake capacity has a separate check.
    for index in range(4):
        client = Terminal(ports[0], f"capacity-{index}")
        client.wait(PROMPT)
        occupied.append(client)
    counts(sessions=4)
    excess = Terminal(ports[0], "capacity-excess")
    wait_until(lambda: excess.process.poll() is not None, "fifth login refused at max-sessions=4", 20)
    require("capacity.four-sessions", excess.process.returncode != 0 and not re.search(PROMPT, excess.stdout),
            "four authenticated shells coexist; fifth cannot start")
    counts(sessions=4)
    # Native admission exposes two pending workers. A QEMU hostfwd TCP accept
    # alone says nothing about guest admission, so require server identification
    # and PID1 pending counts, then prove an authenticated shell still responds.
    holds = []
    try:
        for index in range(2):
            hold = socket.create_connection(("127.0.0.1", ports[0]), timeout=10)
            hold.settimeout(10)
            holds.append(hold)
            banner = bytearray()
            while b"\n" not in banner and len(banner) < 255:
                piece = hold.recv(255 - len(banner))
                if not piece:
                    break
                banner.extend(piece)
            (work / f"pending-{index}.log").write_bytes(banner)
            require(f"capacity.pending-{index}.native-banner", bytes(banner).startswith(b"SSH-2.0-") and b"\n" in banner,
                    "unauthenticated socket reached native SSH worker")
        counts(sessions=4, pending=2)
        require("capacity.pending-responsiveness", b"PENDING_HELD_OK" in occupied[1].command("echo PENDING_HELD_OK"),
                "authenticated shell completes a command with both pending slots occupied")
    finally:
        for hold in holds:
            hold.close()
    counts(sessions=4, pending=0)
    require("capacity.pending-reaped", True, "both unauthenticated workers released after socket disconnect")

    config("max-sessions", "2")
    reload_ok()
    counts(sessions=4)
    for index, client in enumerate(occupied):
        marker = f"EXISTING_SESSION_{index}_OK"
        require(f"reload.existing-session-{index}", marker.encode() in client.command(f"echo {marker}"),
                "lowered limit preserves an already authenticated session")
    excess = Terminal(ports[0], "capacity-lowered-excess")
    wait_until(lambda: excess.process.poll() is not None, "login refused after max-sessions lowered to2", 20)
    require("capacity.lowered-limit-refused", excess.process.returncode != 0 and not re.search(PROMPT, excess.stdout),
            "new login cannot exceed the lower configured limit")
    counts(sessions=4)
    first, second = occupied[:2]
    start = len(first.stdout)
    first.send(b"sleep 60\n")
    first.wait(rb"sleep 60", start)
    abandoned = wait_until(running_sleep, "foreground job running before abrupt disconnect")
    first.kill()  # Abrupt transport loss must reap the shell and foreground job.
    counts(sessions=3)
    wait_until(lambda: not (abandoned & inventory().keys()), "disconnected foreground job reaped")
    for client in occupied[2:]:
        client.kill()
    counts(sessions=1)
    replacement = Terminal(ports[0], "capacity-replacement")
    replacement.wait(PROMPT)
    counts(sessions=2)
    require("disconnect.capacity-reclaimed", b"REPLACEMENT_OK" in replacement.command("echo REPLACEMENT_OK"),
            "disconnected foreground job and session release capacity for a fresh login")
    second.kill()
    replacement.kill()
    counts()

    victim = Terminal(ports[0], "signer-fault-victim")
    victim.wait(PROMPT)
    survivor = Terminal(ports[0], "signer-fault-survivor", extra=("-o", "RekeyLimit=1K"))
    survivor.wait(PROMPT)
    counts(sessions=2)
    fault = console("fault remote-signer", rb"REMOTE_SIGNER_FAULT_INJECTED")
    require("signer-fault.injected", b"fault: refused" not in fault,
            "PID 1 delivered a signer-only fault to the first authenticated worker")
    wait_until(lambda: victim.process.poll() is not None, "signer fault closes the selected SSH connection")
    require("signer-fault.victim-disconnected", victim.process.returncode != 0,
            "selected SSH connection closed after its signer endpoint died")
    counts(sessions=1)
    debug = work / "signer-fault-survivor.debug.log"
    offset = debug.stat().st_size
    body = survivor.command(f"cat {REKEY_OUTPUT_PATH}")
    require("signer-fault.survivor-output", re.search(rb"(?:^|\n)R{2048}\r?\n", body) is not None,
            "second SSH connection remains usable after the fault")
    wait_until(lambda: b"SSH2_MSG_NEWKEYS received" in debug.read_bytes()[offset:],
               "surviving SSH connection completes rekey after signer fault")
    require("signer-fault.survivor-rekey", survivor.process.poll() is None and
            b"SURVIVOR_OK" in survivor.command("echo SURVIVOR_OK"),
            "surviving worker retains its host identity reference")
    admitted = Terminal(ports[0], "signer-fault-replacement")
    admitted.wait(PROMPT)
    counts(sessions=2)
    require("signer-fault.capacity-reclaimed", b"ADMITTED_OK" in admitted.command("echo ADMITTED_OK"),
            "closed worker releases its admission slot")
    survivor.kill()
    admitted.kill()
    counts()

    config("port", "2222")
    reload_ok()
    before = status(listener="listening", bind="0.0.0.0:2222")
    require("reload.old-port-closed", not scan(ports[0]), "port22 closed after port2222 replacement")
    pin_identity(ports[1], identity)
    config("port", "0")
    data = console("remote reload")
    require("reload.invalid-refused", b"exit status: 2" in data, "invalid policy reload has nonzero command exit")
    after = status(listener="listening", bind="0.0.0.0:2222")
    require("reload.rollback", after.get("generation") == before.get("generation") and after.get("fingerprint") == identity,
            "rejected snapshot does not change generation, listener or identity")
    rollback = Terminal(ports[1], "rollback-shell")
    rollback.wait(PROMPT)
    require("reload.rollback-login", b"ROLLBACK_LOGIN_OK" in rollback.command("echo ROLLBACK_LOGIN_OK"),
            "old applied policy still accepts login after failed reload")
    rollback.kill()
    counts()
    config("port", "2222")
    config("enabled", "false")
    reload_ok()
    status(enabled="false", listener="closed")
    require("reload.disabled", not scan(ports[1]), "disabling closes the current listener")
    config("enabled", "true")
    reload_ok()
    status(enabled="true", listener="listening", bind="0.0.0.0:2222")
    serial_output = console("net status")
    require("serial.column-zero", re.search(rb"(?<!\r)\n", serial_output) is None,
            "COM1 writes CRLF for every output line")
    session = Terminal(ports[1], "polish-log")
    session.wait(PROMPT)
    log_output = session.command("log")
    require("terminal.log-lines", b"remote connection admitted worker=" in log_output,
            "SSH log keeps each record intact across stdout reads")
    session.send(b"exit\n")
    wait_until(lambda: session.process.poll() is not None, "exit closes remote shell", 15)
    session.pump()
    require("terminal.exit", session.process.returncode == 0,
            "exit sends successful SSH session termination")
    counts()
    session = Terminal(ports[1], "polish-poweroff")
    session.wait(PROMPT)
    session.send(b"poweroff\n")
    wait_until(lambda: session.process.poll() is not None, "poweroff closes SSH", 15)
    session.pump()
    require("terminal.poweroff-close", session.process.returncode == 0 and
            b"Operation timed out" not in session.error_path.read_bytes() and
            b"Broken pipe" not in session.error_path.read_bytes(),
            "requesting OpenSSH session closes before machine power-off")
    code = guest.wait(timeout=30)
    serial.close()
    guest, serial = None, None
    require("boot1.poweroff", code == 0, "guest powered off after SSH close")
    if os.environ.get("GOOS_REMOTE_SINGLE_BOOT") == "1":
        require("boot-budget", boot_number == 1, "one guest boot")
        print(f"remote: {checks} assertions passed; one boot\nremote report: {work}")
        sys.exit(0)

    boot()
    persisted = status(enabled="true", listener="listening", bind="0.0.0.0:2222", sessions=0, pending=0)
    require("reboot.status-no-legacy-keys", "authorized-keys" not in persisted,
            "remote status no longer reports the retired legacy key path (ADR 0234)")
    require("reboot.config-and-identity", persisted.get("fingerprint") == identity,
            "enabled state, alternate port and serial identity survive the same disk's reboot")
    stored = console("config get system.remote.max-sessions", rb"CONFIG_GET_OK")
    require("reboot.config-session-limit", re.search(rb"(?:^|\n)2\r?\n", stored) is not None,
            "configured session limit persisted in the configuration store")
    pin_identity(ports[1], identity)
    result = console("hostname")
    require("reboot.hostname-persisted", b"remote-test" in result, "durable hostname survives disk reboot")
    result = console("user show remote-admin")
    require("reboot.key-removal-persisted", b" yes 1" in result,
            "removed key remains absent after reboot")
    rejected_login("reboot.removed-key-refused", ports[1], key="second")
    require("migration.legacy-file-retained", (work / "migration.pub").read_bytes().strip() in
            console("cat /home/user/remote-keys/migration_keys"), "reboot keeps the original legacy key file")
    rejected_login("migration.reboot-refused", ports[1], key="migration", user="migrated")
    console(migration_command, rb"MIGRATE_EXISTS_OK")
    require("migration.revocation-retained", b" yes 0" in console("user show migrated"),
            "repeated migration leaves the imported account without a key")
    rejected_login("migration.reimport-refused", ports[1], key="migration", user="migrated")
    persisted_back = work / "sftp-fetched" / "persisted-after-reboot.bin"
    sftp_batch(ports[1], "reboot.sftp", ["pwd", "ls -1 sftp-many", f'get sftp-persist.bin "{persisted_back}"', "rm sftp-persist.bin"])
    require("reboot.sftp-sha256", sha256(persisted_back) == sha256(work / "sftp-local" / "sftp-persist.bin"),
            "the uploaded file survives a reboot of the same disk byte for byte")
    rebooted = Terminal(ports[1], "reboot-shell")
    rebooted.wait(PROMPT)
    require("reboot.login", b"REBOOT_LOGIN_OK" in rebooted.command("echo REBOOT_LOGIN_OK"),
            "OpenSSH strict pinned-host-key login after reboot")
    start = len(rebooted.stdout)
    rebooted.command(f"cat {RECOVERED_HOST_KEY_PATH}")
    rebooted.wait(rb"exit status: [1-9][0-9]*\r?\n", start)
    body = bytes(rebooted.stdout[start:])
    require("login.private-key-denied", b"CAT_PROCESS_OK" not in body and
            re.search(rb"(?:^|\n)cat: " + re.escape(RECOVERED_HOST_KEY_PATH.encode()) + rb": permission denied\r?\n", body) is not None,
            "read of the fingerprint-proven persistent private key failed at the login VFS scope")
    rebooted.send(b"\x04")
    wait_until(lambda: rebooted.process.poll() is not None, "reboot shell EOF disconnect")
    counts()
    poweroff()
    require("boot-budget", boot_number == 2, "exactly two sequential boots of the same unmodified disk")
    print(f"remote: {checks} assertions passed; two persistent boots\nremote report: {work}")
finally:
    for child in reversed(children):
        if child.poll() is None:
            child.terminate()
            try:
                child.wait(timeout=5)
            except subprocess.TimeoutExpired:
                child.kill()
                child.wait(timeout=5)
    for terminal in terminals:
        os.close(terminal.master)
        terminal.output.close()
        terminal.error.close()
    report.close()
PY
