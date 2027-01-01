SHELL := /bin/sh

BUILD_DIR := build
CACHE_DIR := $(BUILD_DIR)/cache
# GOTOOLCHAIN=local: the go command never downloads another toolchain; the
# pinned one (tools/toolchain.versions) is the one on PATH.
BUILD_ENV := GOTOOLCHAIN=local GOCACHE=$(abspath $(CACHE_DIR)/go) XDG_CACHE_HOME=$(abspath $(CACHE_DIR))
KERNEL_DIR = $(OUT_DIR)/kernel
KERNEL = $(KERNEL_DIR)/goos.efi
KERNEL_IO := $(BUILD_DIR)/kernel/io.o
INIT_IMAGE = $(OUT_DIR)/userspace/init
INIT_ELF = $(OUT_DIR)/userspace/init.elf
INIT_RUNTIME := $(BUILD_DIR)/userspace/runtime.o
SERVICE_IMAGE = $(OUT_DIR)/userspace/fault-probe
SHELL_IMAGE = $(OUT_DIR)/userspace/shell
SHELL_ELF = $(OUT_DIR)/userspace/shell.elf
VFS_IMAGE = $(OUT_DIR)/userspace/vfs
VFS_ELF = $(OUT_DIR)/userspace/vfs.elf
# Every directory under userspace/bin is one command in /system/bin. Nothing
# lists them: adding a directory adds the command, and the index PID 1 and the
# shell read is generated from the manifests the commands declare (ADR 0080).
# The boot archive carries the recovery subset tools/initramfs names
# (ADR 0175).
VALIDATION_COMMANDS := cryptoprobe trustprobe memreclaim threadprobe goprobe identityprobe
# Commands built with the goroutine runtime (ADR 0204): the TinyGo root
# tools/goroutineroot prepares and the goroutine target.
GOROUTINE_COMMANDS := goprobe
COMMANDS = $(filter-out $(if $(filter 0,$(VALIDATION)),$(VALIDATION_COMMANDS)),$(sort $(notdir $(wildcard userspace/bin/*))))
COMMAND_DIR = $(OUT_DIR)/userspace/bin
COMMAND_ELF_DIR = $(OUT_DIR)/userspace/bin-elf
COMMAND_IMAGES = $(addprefix $(COMMAND_DIR)/,$(COMMANDS))
COMMAND_ELFS = $(addsuffix .elf,$(addprefix $(COMMAND_ELF_DIR)/,$(COMMANDS)))
COMMAND_INDEX = $(OUT_DIR)/userspace/commands
BLOCK_IMAGE = $(OUT_DIR)/userspace/block
BLOCK_ELF = $(OUT_DIR)/userspace/block.elf
VIRTIO_BLOCK_IMAGE = $(OUT_DIR)/userspace/virtio-blk
VIRTIO_BLOCK_ELF = $(OUT_DIR)/userspace/virtio-blk.elf
FAT32_IMAGE = $(OUT_DIR)/userspace/fat32
FAT32_ELF = $(OUT_DIR)/userspace/fat32.elf
EXT4_IMAGE = $(OUT_DIR)/userspace/ext4
EXT4_ELF = $(OUT_DIR)/userspace/ext4.elf
LOG_IMAGE = $(OUT_DIR)/userspace/log
LOG_ELF = $(OUT_DIR)/userspace/log.elf
CONFIG_IMAGE = $(OUT_DIR)/userspace/config
CONFIG_ELF = $(OUT_DIR)/userspace/config.elf
TTY_IMAGE = $(OUT_DIR)/userspace/tty
TTY_ELF = $(OUT_DIR)/userspace/tty.elf
NETD_IMAGE = $(OUT_DIR)/userspace/netd
NETD_ELF = $(OUT_DIR)/userspace/netd.elf
VIRTIO_NET_IMAGE = $(OUT_DIR)/userspace/virtio-net
VIRTIO_NET_ELF = $(OUT_DIR)/userspace/virtio-net.elf
RESOLVED_IMAGE = $(OUT_DIR)/userspace/resolved
RESOLVED_ELF = $(OUT_DIR)/userspace/resolved.elf
LINUXSOCKD_IMAGE = $(OUT_DIR)/userspace/linuxsockd
LINUXSOCKD_ELF = $(OUT_DIR)/userspace/linuxsockd.elf
REMOTED_IMAGE = $(OUT_DIR)/userspace/remoted
REMOTED_ELF = $(OUT_DIR)/userspace/remoted.elf
REMOTED_WORKER_IMAGE = $(OUT_DIR)/userspace/remoted-worker
REMOTED_WORKER_ELF = $(OUT_DIR)/userspace/remoted-worker.elf
SFTPD_IMAGE = $(OUT_DIR)/userspace/sftpd
SFTPD_ELF = $(OUT_DIR)/userspace/sftpd.elf
IDENTITYD_IMAGE = $(OUT_DIR)/userspace/identityd
IDENTITYD_ELF = $(OUT_DIR)/userspace/identityd.elf
# tools/stackframes bounds every stack frame by the unmapped guard below the
# stack (ADR 0088). It runs on every userspace ELF before elf2native turns it
# into an image, and on the kernel right after it is linked.
STACKFRAMES_SOURCES := $(wildcard tools/stackframes/*.go) kernel/loader/native.go kernel/arch/amd64/stack.go
STACKFRAMES = $(BUILD_ENV) go run ./tools/stackframes
EFI_IMAGE = $(OUT_DIR)/iso/efi.img
VARIANT_ISO = $(OUT_DIR)/goos-x86_64.iso
ISO := $(BUILD_DIR)/goos-x86_64.iso
INITRAMFS = $(OUT_DIR)/initramfs/initramfs.tar
# RECOVERY=1 boots an ISO whose archive asks PID 1 for recovery mode, to
# diagnose or check a volume (ADR 0175). It is a separate archive and ISO in
# the same variant tree; nothing else is rebuilt for it.
RECOVERY ?= 0
ifeq ($(filter $(RECOVERY),0 1),)
$(error RECOVERY must be 0 or 1)
endif
RECOVERY_INITRAMFS = $(OUT_DIR)/initramfs/initramfs-recovery.tar
RECOVERY_EFI_IMAGE = $(OUT_DIR)/iso/efi-recovery.img
RECOVERY_ISO = $(OUT_DIR)/goos-x86_64-recovery.iso
RUN_ISO = $(if $(filter 1,$(RECOVERY)),$(RECOVERY_ISO),$(ISO))
# The installed system (ADR 0175): the tree tools/sysimage lays out from this
# build, and the volume made from it. DISK is the disk run and run-gui boot
# from. It is made from the system when it does not exist and never touched
# when it does; make disk-overwrite replaces it.
SYSTEM_TREE = $(OUT_DIR)/system
SYSTEM_IMAGE = $(OUT_DIR)/system.img
SYSTEM_TREE_INPUTS = $(OUT_DIR)/system.inputs
SYSTEM_TREE_STATE = $(OUT_DIR)/system.state
DISK ?= $(BUILD_DIR)/goos-disk.img
QEMU := qemu-system-x86_64
QEMU_SHARE ?= /opt/local/share/qemu
OVMF_CODE ?= $(QEMU_SHARE)/edk2-x86_64-code.fd
# Guest RAM for run and the QEMU tests, in QEMU -m syntax. q35 places RAM
# above 4 GiB once the guest has more than 2.75 GiB (ADR 0103).
MEMORY ?= 512M
# Guest processors for interactive QEMU runs: one socket, SMP cores, one
# thread per core. This is unrelated to make's -j build parallelism.
SMP ?= 1
# Cocoa is the native QEMU display backend on the primary macOS development
# host. Other hosts can select an available backend without changing targets,
# for example QEMU_DISPLAY=gtk or QEMU_DISPLAY=sdl.
QEMU_DISPLAY ?= cocoa
# NET=user attaches one legacy virtio-net function to QEMU user networking
# (ADR 0190, 0191); NET=none runs without a network. The function sits at
# slot 4, whose INTA the Q35 firmware routes to a line the disk does not use.
NET ?= user
ifeq ($(filter $(NET),user none),)
$(error NET must be user or none)
endif
NET_MAC ?= 52:54:00:12:34:56
ifeq ($(NET),user)
QEMU_NET_FLAGS = -netdev user,id=goosnet -device virtio-net-pci,netdev=goosnet,disable-modern=on,mac=$(NET_MAC),addr=0x4
else
QEMU_NET_FLAGS =
endif
QEMU_COMMON_FLAGS = -machine q35 -m $(MEMORY) -smp cpus=$(SMP),sockets=1,cores=$(SMP),threads=1 -drive if=pflash,format=raw,readonly=on,file=$(OVMF_CODE) -drive if=none,id=goosdisk,format=raw,file=$(DISK) -device virtio-blk-pci,drive=goosdisk,disable-modern=on $(QEMU_NET_FLAGS) -serial stdio -no-reboot
QEMU_FLAGS = $(QEMU_COMMON_FLAGS) -display none
QEMU_GUI_FLAGS = $(QEMU_COMMON_FLAGS) -device VGA -display $(QEMU_DISPLAY)
SOURCE_DATE_EPOCH ?= 0
HZ ?= 250
ifeq ($(filter $(HZ),100 250 1000),)
$(error HZ must be 100, 250, or 1000)
endif
BUILD_CONFIG := $(BUILD_DIR)/config/build
DIAG ?= 0
ifeq ($(filter $(DIAG),0 1),)
$(error DIAG must be 0 or 1)
endif
VALIDATION ?= 0
ifeq ($(filter $(VALIDATION),0 1),)
$(error VALIDATION must be 0 or 1)
endif
EXT4_RESTART_GATE ?= 0
ifeq ($(filter $(EXT4_RESTART_GATE),0 1),)
$(error EXT4_RESTART_GATE must be 0 or 1)
endif
ifeq ($(EXT4_RESTART_GATE),1)
ifneq ($(VALIDATION),1)
$(error EXT4_RESTART_GATE requires VALIDATION=1)
endif
endif
# VFS_PROBE builds the explicit native goroutine VFS acceptance fixture. It is
# deliberately a separate validation variant so ordinary validation boots do
# not run its 4,096-read memory plateau workload.
VFS_PROBE ?= 0
ifeq ($(filter $(VFS_PROBE),0 1),)
$(error VFS_PROBE must be 0 or 1)
endif
ifeq ($(VFS_PROBE),1)
ifneq ($(VALIDATION),1)
$(error VFS_PROBE requires VALIDATION=1)
endif
endif
# VFS_RUNTIME picks how the VFS service is built (ADR 0204): goroutines runs
# its read pool on the native goroutine runtime, serial runs every request on
# one thread. Every build defaults to goroutines; serial is the fallback, and
# the acceptance fixture needs goroutines.
VFS_RUNTIME_DEFAULT := goroutines
VFS_RUNTIME ?= $(VFS_RUNTIME_DEFAULT)
ifeq ($(filter $(VFS_RUNTIME),goroutines serial),)
$(error VFS_RUNTIME must be goroutines or serial)
endif
ifeq ($(VFS_PROBE)$(VFS_RUNTIME),1serial)
$(error VFS_PROBE requires VFS_RUNTIME=goroutines)
endif
VALIDATION_CA_BUNDLE ?=
ifneq ($(strip $(VALIDATION_CA_BUNDLE)),)
ifneq ($(VALIDATION),1)
$(error VALIDATION_CA_BUNDLE requires VALIDATION=1)
endif
endif
override SYSTEM_CA_SOURCE := $(if $(strip $(VALIDATION_CA_BUNDLE)),$(VALIDATION_CA_BUNDLE),security/ca-certificates.pem)
TRUST_UPDATE_KEY ?= security/trust-update-key.pub
TRUST_UPDATE_URL ?= https://bar0metr.github.io/current
VALIDATION_TRUST_UPDATE_KEY ?= tools/trustfixture/testdata/public.key
VALIDATION_TRUST_UPDATE_URL ?=
override SYSTEM_TRUST_KEY_SOURCE := $(if $(filter 1,$(VALIDATION)),$(VALIDATION_TRUST_UPDATE_KEY),$(TRUST_UPDATE_KEY))
override SYSTEM_TRUST_URL := $(if $(filter 1,$(VALIDATION)),$(VALIDATION_TRUST_UPDATE_URL),$(TRUST_UPDATE_URL))


BUILD_TAGS := goos_hz$(HZ)
ifeq ($(DIAG),1)
BUILD_TAGS += goos_diag
endif
ifeq ($(VALIDATION),1)
BUILD_TAGS += goos_validation
endif
ifeq ($(VFS_PROBE),1)
BUILD_TAGS += goos_vfs_probe
endif
ifeq ($(EXT4_RESTART_GATE),1)
BUILD_TAGS += goos_ext4_restart_gate
endif
TINYGO_TAGS := -tags "$(BUILD_TAGS)"
# go_deps lists the Go and assembly files of every project package a userspace
# program imports, as go list sees them under the userspace target's tags, so
# editing any of them rebuilds the program. If go list fails the target is
# forced, and TinyGo reports the error.
USERSPACE_TAGS := uefi baremetal linux amd64 tinygo goos_userspace $(BUILD_TAGS)
go_deps = $(shell $(BUILD_ENV) GOOS=linux GOARCH=amd64 go list -tags "$(USERSPACE_TAGS) $(2)" -deps -f '{{if not .Standard}}{{$$d := .Dir}}{{$$d}} {{range .GoFiles}}{{$$d}}/{{.}} {{end}}{{range .SFiles}}{{$$d}}/{{.}} {{end}}{{end}}' $(1) 2>/dev/null || echo FORCE)
go_host_deps = $(shell $(BUILD_ENV) go list -deps -f '{{if not .Standard}}{{$$d := .Dir}}{{range .GoFiles}}{{$$d}}/{{.}} {{end}}{{range .SFiles}}{{$$d}}/{{.}} {{end}}{{range .EmbedFiles}}{{$$d}}/{{.}} {{end}}{{end}}' $(1) 2>/dev/null || echo FORCE)
go_host_dirs = $(shell $(BUILD_ENV) go list -deps -f '{{if not .Standard}}{{.Dir}}{{end}}' $(1) 2>/dev/null || echo FORCE)
SYSTEM_TREE_SOURCES = $(call go_host_deps,./tools/sysimage ./tools/truststore) go.mod $(wildcard go.sum)
SYSTEM_TREE_SOURCE_DIRS = $(call go_host_dirs,./tools/sysimage ./tools/truststore)
SYSTEM_IMAGE_SOURCES = $(call go_host_deps,./tools/mkfat32) $(call go_host_dirs,./tools/mkfat32) go.mod $(wildcard go.sum)
STACKFRAMES_SOURCES += $(call go_host_deps,./tools/stackframes) $(call go_host_dirs,./tools/stackframes)
ELF2NATIVE_SOURCES := $(call go_host_deps,./tools/elf2native) $(call go_host_dirs,./tools/elf2native)
MKISO_SOURCES := $(call go_host_deps,./tools/mkiso) $(call go_host_dirs,./tools/mkiso)

# OPT is TinyGo's optimisation level for the kernel and every userspace image.
# TinyGo accepts 0, 1, 2, s, and z; 2 is its highest speed level (there is no 3).
# 2 is the default, measured faster than z (the smallest) in ADR 0090.
OPT ?= 2
ifeq ($(filter $(OPT),1 2 s z),)
$(error OPT must be 1, 2, s, or z)
endif
# The release comes from internal/version/version.go, the only place it is
# written; the kernel banner, uname, and system.build.release all read it there.
VERSION := $(shell sed -n 's/^[[:space:]]*Release[[:space:]]*=[[:space:]]*"\(.*\)"/\1/p' internal/version/version.go)
# Each configuration builds into its own tree, so switching HZ, DIAG,
# VALIDATION, VFS_PROBE, EXT4_RESTART_GATE, VFS_RUNTIME, or OPT keeps objects
# from different configurations apart. The name includes the optimization level,
# so an older default's tree cannot replace the selected configuration.
OUT_DIR := $(BUILD_DIR)/variants/hz$(HZ)$(if $(filter 1,$(DIAG)),-diag)$(if $(filter 1,$(VALIDATION)),-validation)$(if $(filter 1,$(VFS_PROBE)),-vfsprobe)$(if $(filter 1,$(EXT4_RESTART_GATE)),-ext4-restart)$(if $(filter-out $(VFS_RUNTIME_DEFAULT),$(VFS_RUNTIME)),-vfs$(VFS_RUNTIME))-opt$(OPT)$(if $(filter-out 0,$(SOURCE_DATE_EPOCH)),-epoch$(SOURCE_DATE_EPOCH))

.DEFAULT_GOAL := all

FORCE:

.PHONY: stress-linux-stream FORCE all kernel userspace initramfs iso recovery-iso system-tree system-image disk disk-overwrite run-disk test-disk test-system-boot test-network run run-gui run-debug release-check test test-all test-unit test-race test-integration test-security test-boot test-memory bench-allocator bench-allocator-guest allocator-report test-lscpu test-smp test-native-threads test-thread-gc test-thread-allocator bench-thread-allocator test-console-gui test-stress test-storage-stress test-fat32 test-fat32-stress test-ext4-unit test-ext4-stress test-ext4-mutations test-volumes test-ext4-rw test-partitions test-latency test-microbench test-performance test-reproducible lint fmt docs clean distclean toolchain-check version help linux-fixtures test-linux-reference test-linux-elf test-linux-abi test-linux-boot test-linux-aslr test-linux-musl test-linux-vfs test-linux-security test-linux-all test-linux-busybox test-linux-network test-linux-7zip test-linux-tty test-linux-interactive test-linux-nano profile-locks test-linux-bench test-linux-kernel-reference test-linux-process test-linux-exec test-linux-fork test-linux-pipe test-linux-signals test-linux-poll test-linux-shell test-linux-process-reference pve-doctor pve-artifacts test-pve-smoke test-pve-lscpu test-pve-smp test-pve-threads test-pve-linux test-pve-network test-pve-linux-network test-pve-7zip test-pve-nano test-pve-ext4 pve-run test-pvelab test-hardware bench-pve-linux-network bench-pve-linux-network-diag bench-pve-linux-network-hz

all: iso

kernel: $(KERNEL).checked

$(KERNEL).checked: $(KERNEL) $(STACKFRAMES_SOURCES)
	@$(STACKFRAMES) $(KERNEL)
	@touch $@


$(KERNEL_IO): kernel/arch/amd64/io.S
	@mkdir -p $(dir $@)
	clang -target x86_64-unknown-windows-gnu -ffreestanding -c $< -o $@

# The kernel also imports a few userspace protocol packages (the launch and
# startup formats), so their sources are prerequisites too.
KERNEL_LIBRARY = $(shell $(BUILD_ENV) GOOS=linux GOARCH=amd64 go list -e -tags "uefi baremetal linux amd64 tinygo $(BUILD_TAGS)" -deps -f '{{if .Error}}{{if ne .ImportPath "device/uefi"}}FORCE {{end}}{{else}}{{if and (not .Standard) .Module (eq .Module.Path "goos")}}{{$$d := .Dir}}{{$$d}} {{range .GoFiles}}{{$$d}}/{{.}} {{end}}{{range .SFiles}}{{$$d}}/{{.}} {{end}}{{end}}{{end}}' ./kernel 2>/dev/null || echo FORCE)
$(KERNEL): $(shell find $(CURDIR)/kernel $(CURDIR)/internal \( -type f -o -type d \)) $(filter-out $(CURDIR)/kernel/% $(CURDIR)/internal/%,$(KERNEL_LIBRARY)) go.mod $(KERNEL_IO)
	@mkdir -p $(KERNEL_DIR)
	$(BUILD_ENV) SOURCE_DATE_EPOCH=$(SOURCE_DATE_EPOCH) tools/tinygo.sh build $(TINYGO_TAGS) -target=tinygo/targets/goos-amd64.json -opt=$(OPT) -no-debug -o $@ ./kernel
	@nm -n $@ > $(KERNEL_DIR)/goos.sym 2>/dev/null || true

SERVICE_NAMES := init fault-probe shell vfs block virtio-blk fat32 ext4 log config tty netd virtio-net resolved linuxsockd remoted remoted-worker sftpd identityd
.PHONY: $(addprefix service-,$(SERVICE_NAMES)) $(addprefix command-,$(COMMANDS)) kernel-iso boot-service-vfs
$(addprefix service-,$(SERVICE_NAMES)): service-%: $(OUT_DIR)/userspace/%
$(addprefix command-,$(COMMANDS)): command-%: $(COMMAND_DIR)/%
kernel-iso: iso
boot-service-vfs: iso

$(COMMAND_ELFS) $(INIT_ELF) $(SHELL_ELF) $(VFS_ELF) $(BLOCK_ELF) $(VIRTIO_BLOCK_ELF) $(FAT32_ELF) $(EXT4_ELF) $(LOG_ELF) $(CONFIG_ELF) $(TTY_ELF) $(NETD_ELF) $(VIRTIO_NET_ELF) $(RESOLVED_ELF) $(LINUXSOCKD_ELF) $(REMOTED_ELF) $(REMOTED_WORKER_ELF) $(SFTPD_ELF) $(IDENTITYD_ELF): go.mod go.sum

userspace: $(INIT_IMAGE) $(SERVICE_IMAGE) $(VFS_IMAGE) $(SHELL_IMAGE) $(COMMAND_IMAGES) $(COMMAND_INDEX) $(BLOCK_IMAGE) $(VIRTIO_BLOCK_IMAGE) $(LOG_IMAGE) $(CONFIG_IMAGE) $(TTY_IMAGE) $(FAT32_IMAGE) $(EXT4_IMAGE) $(NETD_IMAGE) $(VIRTIO_NET_IMAGE) $(RESOLVED_IMAGE) $(LINUXSOCKD_IMAGE) $(REMOTED_IMAGE) $(REMOTED_WORKER_IMAGE) $(SFTPD_IMAGE) $(IDENTITYD_IMAGE)

$(INIT_RUNTIME): userspace/runtime/amd64.S
	@mkdir -p $(dir $@)
	clang -target x86_64-unknown-none-elf -ffreestanding -mno-red-zone -c $< -o $@

$(INIT_ELF): $(call go_deps,./userspace/cmd/init) tinygo/targets/goos-userspace-amd64.json userspace/runtime/amd64.ld $(INIT_RUNTIME)
	@mkdir -p $(OUT_DIR)/userspace
	$(BUILD_ENV) tools/tinygo.sh build $(TINYGO_TAGS) -target=tinygo/targets/goos-userspace-amd64.json -opt=$(OPT) -no-debug -o $@ ./userspace/cmd/init

$(INIT_IMAGE): $(INIT_ELF) tools/elf2native/main.go $(ELF2NATIVE_SOURCES) kernel/loader/native.go kernel/loader/native_encode.go $(STACKFRAMES_SOURCES)
	@$(STACKFRAMES) $(INIT_ELF)
	$(BUILD_ENV) go run ./tools/elf2native $(INIT_ELF) $@

$(SHELL_ELF): $(call go_deps,./userspace/cmd/shell) tinygo/targets/goos-userspace-amd64.json userspace/runtime/amd64.ld $(INIT_RUNTIME)
	@mkdir -p $(OUT_DIR)/userspace
	$(BUILD_ENV) tools/tinygo.sh build $(TINYGO_TAGS) -target=tinygo/targets/goos-userspace-amd64.json -opt=$(OPT) -no-debug -o $@ ./userspace/cmd/shell

$(SHELL_IMAGE): $(SHELL_ELF) tools/elf2native/main.go $(ELF2NATIVE_SOURCES) kernel/loader/native.go kernel/loader/native_encode.go $(STACKFRAMES_SOURCES)
	@$(STACKFRAMES) $(SHELL_ELF)
	$(BUILD_ENV) go run ./tools/elf2native $(SHELL_ELF) $@

$(VFS_IMAGE): $(VFS_ELF) tools/elf2native/main.go $(ELF2NATIVE_SOURCES) kernel/loader/native.go kernel/loader/native_encode.go $(STACKFRAMES_SOURCES)
	@$(STACKFRAMES) $(VFS_ELF)
	$(BUILD_ENV) go run ./tools/elf2native $(VFS_ELF) $@

.SECONDEXPANSION:
$(filter-out $(addsuffix .elf,$(addprefix $(COMMAND_ELF_DIR)/,fetch trustprobe trust $(GOROUTINE_COMMANDS))),$(COMMAND_ELFS)): $(COMMAND_ELF_DIR)/%.elf: $$(wildcard userspace/bin/$$*/*.go) $$(call go_deps,./userspace/bin/$$*) tinygo/targets/goos-userspace-amd64.json userspace/runtime/amd64.ld $(INIT_RUNTIME)
	@mkdir -p $(COMMAND_ELF_DIR)
	$(BUILD_ENV) tools/tinygo.sh build $(TINYGO_TAGS) -target=tinygo/targets/goos-userspace-amd64.json -opt=$(OPT) -no-debug -o $@ ./userspace/bin/$*

GOROUTINE_ROOT := $(BUILD_DIR)/toolchains/goroutines
GOROUTINE_ROOT_STAMP := $(GOROUTINE_ROOT)/goroutineroot.json
GOROUTINE_TARGET := tinygo/targets/goos-userspace-goroutines-amd64.json
GOROUTINE_ROOT_SOURCES := $(wildcard tools/goroutineroot/*.go tools/internal/compatroot/*.go internal/repobuild/*.go tinygo/goroutines/*.txt) tinygo/runtime/native.go.txt
# The root is a copy-on-write mirror of the installed TinyGo with the
# scheduler files replaced; it is made again whenever an input changes.
# Independent make processes share the root: tools/rootlock lets a writer
# replace it only while no build reads it.
$(GOROUTINE_ROOT_STAMP): $(GOROUTINE_ROOT_SOURCES) tools/prepare-goroutines.sh
	$(BUILD_ENV) sh tools/prepare-goroutines.sh $(GOROUTINE_ROOT) $(abspath $(CACHE_DIR))
GOROUTINE_BUILD = $(BUILD_ENV) go run ./tools/rootlock shared -stamp goroutineroot.json $(abspath $(GOROUTINE_ROOT)) -- env TINYGOROOT=$(abspath $(GOROUTINE_ROOT)) GOOS_BUILD_CACHE=$(abspath $(CACHE_DIR)) TINYGO_CACHE_NAMESPACE=goroutines tools/tinygo.sh build $(TINYGO_TAGS) -target=$(GOROUTINE_TARGET) -opt=$(OPT) -no-debug

# Recipe changes must invalidate VFS images from older build trees, including
# an ordinary tree that holds a VFS of the runtime a former default chose.
$(VFS_ELF): Makefile

ifeq ($(VFS_RUNTIME),serial)
$(VFS_ELF): $(call go_deps,./userspace/cmd/vfs) tinygo/targets/goos-userspace-amd64.json userspace/runtime/amd64.ld $(INIT_RUNTIME)
	@mkdir -p $(OUT_DIR)/userspace
	$(BUILD_ENV) tools/tinygo.sh build $(TINYGO_TAGS) -target=tinygo/targets/goos-userspace-amd64.json -opt=$(OPT) -no-debug -o $@ ./userspace/cmd/vfs
else
$(VFS_ELF): $(call go_deps,./userspace/cmd/vfs,goos_goroutines) $(GOROUTINE_ROOT_STAMP) $(GOROUTINE_TARGET) userspace/runtime/amd64.ld $(INIT_RUNTIME)
	@mkdir -p $(OUT_DIR)/userspace
	$(GOROUTINE_BUILD) -o $@ ./userspace/cmd/vfs
endif

$(addsuffix .elf,$(addprefix $(COMMAND_ELF_DIR)/,$(GOROUTINE_COMMANDS))): $(COMMAND_ELF_DIR)/%.elf: $$(wildcard userspace/bin/$$*/*.go) $$(call go_deps,./userspace/bin/$$*,goos_goroutines) $(wildcard userspace/runtime/goroutine/*.go) $(GOROUTINE_ROOT_STAMP) $(GOROUTINE_TARGET) userspace/runtime/amd64.ld $(INIT_RUNTIME)
	@mkdir -p $(COMMAND_ELF_DIR)
	$(GOROUTINE_BUILD) -o $@ ./userspace/bin/$*

COMPAT_TOOLCHAIN_ID := $(BUILD_DIR)/toolchains/identity
$(COMPAT_TOOLCHAIN_ID): FORCE tools/toolchain.versions
	@mkdir -p $(dir $@)
	@set -e; tmp=$$(mktemp '$@.tmp.XXXXXX'); trap 'rm -f "$$tmp"' EXIT; \
		{ command -v go; $(BUILD_ENV) go env GOROOT GOVERSION; command -v "$${TINYGO_BIN:-tinygo}"; $(BUILD_ENV) tools/tinygo.sh env TINYGOROOT; $(BUILD_ENV) tools/tinygo.sh version; } > "$$tmp"; \
		cmp -s "$$tmp" '$@' || mv "$$tmp" '$@'

CRYPTO_ROOT := $(BUILD_DIR)/toolchains/crypto
CRYPTO_ROOT_STAMP := $(CRYPTO_ROOT)/.stamp
CRYPTO_COMPAT_SOURCES := $(wildcard tools/cryptocompat/*.go tools/internal/compatroot/*.go internal/repobuild/*.go) tinygo/runtime/native.go.txt tools/prepare-compat.sh tools/toolchain.versions $(COMPAT_TOOLCHAIN_ID) go.mod go.sum
$(CRYPTO_ROOT_STAMP): $(CRYPTO_COMPAT_SOURCES)
	@mkdir -p $(dir $(CRYPTO_ROOT))
	$(BUILD_ENV) sh tools/prepare-compat.sh crypto $(CRYPTO_ROOT) $(CACHE_DIR)

TLS_ROOT := $(BUILD_DIR)/toolchains/tls
TLS_ROOT_STAMP := $(TLS_ROOT)/.stamp
TLS_COMPAT_SOURCES := $(wildcard tools/cryptocompat/*.go tools/tlscompat/*.go tools/internal/compatroot/*.go internal/repobuild/*.go tinygo/runtime/*.txt) tools/prepare-compat.sh tools/toolchain.versions $(COMPAT_TOOLCHAIN_ID) go.mod go.sum
$(TLS_ROOT_STAMP): $(TLS_COMPAT_SOURCES)
	@mkdir -p $(dir $(TLS_ROOT))
	$(BUILD_ENV) sh tools/prepare-compat.sh tls $(TLS_ROOT) $(CACHE_DIR)

$(addsuffix .elf,$(addprefix $(COMMAND_ELF_DIR)/,fetch trustprobe trust)): $(COMMAND_ELF_DIR)/%.elf: $$(wildcard userspace/bin/$$*/*.go) $$(call go_deps,./userspace/bin/$$*) $(TLS_ROOT_STAMP) tools/build-tls.sh tinygo/targets/goos-userspace-amd64.json userspace/runtime/amd64.ld $(INIT_RUNTIME)
	@mkdir -p $(COMMAND_ELF_DIR)
	$(BUILD_ENV) GOOS_BUILD_CACHE=$(abspath $(CACHE_DIR)) COMPAT_ROOT=$(abspath $(TLS_ROOT)) sh tools/build-tls.sh $@ ./userspace/bin/$* '$(BUILD_TAGS)' $(OPT)

$(COMMAND_IMAGES): $(COMMAND_DIR)/%: $(COMMAND_ELF_DIR)/%.elf tools/elf2native/main.go $(ELF2NATIVE_SOURCES) kernel/loader/native.go kernel/loader/native_encode.go $(STACKFRAMES_SOURCES)
	@mkdir -p $(COMMAND_DIR)
	@$(STACKFRAMES) $<
	$(BUILD_ENV) go run ./tools/elf2native $< $@

.PHONY: command-index
command-index: $(COMMAND_INDEX)

# The directory itself is a prerequisite: removing a command changes no source
# file, only the listing, and the index must drop it.
$(COMMAND_INDEX): userspace/bin $(wildcard userspace/bin/*/) $(wildcard userspace/bin/*/*.go) tools/commands/main.go userspace/commands/commands.go
	@mkdir -p $(dir $@)
	@$(if $(filter 0,$(VALIDATION)),rm -f $(addprefix $(COMMAND_DIR)/,$(VALIDATION_COMMANDS)),true)
	@set -e; tmp='$@.tmp'; trap 'rm -f "$$tmp"' EXIT; \
		$(BUILD_ENV) GOOS_VALIDATION=$(VALIDATION) go run ./tools/commands userspace/bin "$$tmp"; \
		cmp -s "$$tmp" '$@' || mv "$$tmp" '$@'

$(BLOCK_ELF): $(call go_deps,./userspace/cmd/block) tinygo/targets/goos-userspace-amd64.json userspace/runtime/amd64.ld $(INIT_RUNTIME)
	@mkdir -p $(OUT_DIR)/userspace
	$(BUILD_ENV) tools/tinygo.sh build $(TINYGO_TAGS) -target=tinygo/targets/goos-userspace-amd64.json -opt=$(OPT) -no-debug -o $@ ./userspace/cmd/block

$(BLOCK_IMAGE): $(BLOCK_ELF) tools/elf2native/main.go $(ELF2NATIVE_SOURCES) kernel/loader/native.go kernel/loader/native_encode.go $(STACKFRAMES_SOURCES)
	@$(STACKFRAMES) $(BLOCK_ELF)
	$(BUILD_ENV) go run ./tools/elf2native $(BLOCK_ELF) $@

# The validation build runs the storage driver on the goroutine runtime, so
# its interrupt waits park a goroutine on real disk interrupts (ADR 0204).
ifeq ($(VALIDATION),1)
$(VIRTIO_BLOCK_ELF): $(call go_deps,./userspace/cmd/virtio-blk,goos_goroutines) $(GOROUTINE_ROOT_STAMP) $(GOROUTINE_TARGET) userspace/runtime/amd64.ld $(INIT_RUNTIME)
	@mkdir -p $(OUT_DIR)/userspace
	$(GOROUTINE_BUILD) -o $@ ./userspace/cmd/virtio-blk
else
$(VIRTIO_BLOCK_ELF): $(call go_deps,./userspace/cmd/virtio-blk) tinygo/targets/goos-userspace-amd64.json userspace/runtime/amd64.ld $(INIT_RUNTIME)
	@mkdir -p $(OUT_DIR)/userspace
	$(BUILD_ENV) tools/tinygo.sh build $(TINYGO_TAGS) -target=tinygo/targets/goos-userspace-amd64.json -opt=$(OPT) -no-debug -o $@ ./userspace/cmd/virtio-blk
endif

$(VIRTIO_BLOCK_IMAGE): $(VIRTIO_BLOCK_ELF) tools/elf2native/main.go $(ELF2NATIVE_SOURCES) kernel/loader/native.go kernel/loader/native_encode.go $(STACKFRAMES_SOURCES)
	@$(STACKFRAMES) $(VIRTIO_BLOCK_ELF)
	$(BUILD_ENV) go run ./tools/elf2native $(VIRTIO_BLOCK_ELF) $@

$(FAT32_ELF): $(call go_deps,./userspace/cmd/fat32) tinygo/targets/goos-userspace-amd64.json userspace/runtime/amd64.ld $(INIT_RUNTIME)
	@mkdir -p $(OUT_DIR)/userspace
	$(BUILD_ENV) tools/tinygo.sh build $(TINYGO_TAGS) -target=tinygo/targets/goos-userspace-amd64.json -opt=$(OPT) -no-debug -o $@ ./userspace/cmd/fat32

$(FAT32_IMAGE): $(FAT32_ELF) tools/elf2native/main.go $(ELF2NATIVE_SOURCES) kernel/loader/native.go kernel/loader/native_encode.go $(STACKFRAMES_SOURCES)
	@$(STACKFRAMES) $(FAT32_ELF)
	$(BUILD_ENV) go run ./tools/elf2native $(FAT32_ELF) $@

$(EXT4_ELF): $(call go_deps,./userspace/cmd/ext4,goos_goroutines) $(GOROUTINE_ROOT_STAMP) $(GOROUTINE_TARGET) userspace/runtime/amd64.ld $(INIT_RUNTIME)
	@mkdir -p $(OUT_DIR)/userspace
	$(GOROUTINE_BUILD) -o $@ ./userspace/cmd/ext4

$(EXT4_IMAGE): $(EXT4_ELF) tools/elf2native/main.go $(ELF2NATIVE_SOURCES) kernel/loader/native.go kernel/loader/native_encode.go $(STACKFRAMES_SOURCES)
	@$(STACKFRAMES) $(EXT4_ELF)
	$(BUILD_ENV) go run ./tools/elf2native $(EXT4_ELF) $@

$(LOG_ELF): $(call go_deps,./userspace/cmd/logd) tinygo/targets/goos-userspace-amd64.json userspace/runtime/amd64.ld $(INIT_RUNTIME)
	@mkdir -p $(OUT_DIR)/userspace
	$(BUILD_ENV) tools/tinygo.sh build $(TINYGO_TAGS) -target=tinygo/targets/goos-userspace-amd64.json -opt=$(OPT) -no-debug -o $@ ./userspace/cmd/logd

$(LOG_IMAGE): $(LOG_ELF) tools/elf2native/main.go $(ELF2NATIVE_SOURCES) kernel/loader/native.go kernel/loader/native_encode.go $(STACKFRAMES_SOURCES)
	@$(STACKFRAMES) $(LOG_ELF)
	$(BUILD_ENV) go run ./tools/elf2native $(LOG_ELF) $@

$(CONFIG_ELF): $(call go_deps,./userspace/cmd/configd) tinygo/targets/goos-userspace-amd64.json userspace/runtime/amd64.ld $(INIT_RUNTIME)
	@mkdir -p $(OUT_DIR)/userspace
	$(BUILD_ENV) tools/tinygo.sh build $(TINYGO_TAGS) -target=tinygo/targets/goos-userspace-amd64.json -opt=$(OPT) -no-debug -o $@ ./userspace/cmd/configd

$(CONFIG_IMAGE): $(CONFIG_ELF) tools/elf2native/main.go $(ELF2NATIVE_SOURCES) kernel/loader/native.go kernel/loader/native_encode.go $(STACKFRAMES_SOURCES)
	@$(STACKFRAMES) $(CONFIG_ELF)
	$(BUILD_ENV) go run ./tools/elf2native $(CONFIG_ELF) $@

$(IDENTITYD_ELF): $(call go_deps,./userspace/cmd/identityd) tinygo/targets/goos-userspace-amd64.json userspace/runtime/amd64.ld $(INIT_RUNTIME)
	@mkdir -p $(OUT_DIR)/userspace
	$(BUILD_ENV) tools/tinygo.sh build $(TINYGO_TAGS) -target=tinygo/targets/goos-userspace-amd64.json -opt=$(OPT) -no-debug -o $@ ./userspace/cmd/identityd

$(IDENTITYD_IMAGE): $(IDENTITYD_ELF) tools/elf2native/main.go $(ELF2NATIVE_SOURCES) kernel/loader/native.go kernel/loader/native_encode.go $(STACKFRAMES_SOURCES)
	@$(STACKFRAMES) $(IDENTITYD_ELF)
	$(BUILD_ENV) go run ./tools/elf2native $(IDENTITYD_ELF) $@

$(TTY_ELF): $(call go_deps,./userspace/cmd/tty) tinygo/targets/goos-userspace-amd64.json userspace/runtime/amd64.ld $(INIT_RUNTIME)
	@mkdir -p $(OUT_DIR)/userspace
	$(BUILD_ENV) tools/tinygo.sh build $(TINYGO_TAGS) -target=tinygo/targets/goos-userspace-amd64.json -opt=$(OPT) -no-debug -o $@ ./userspace/cmd/tty

$(TTY_IMAGE): $(TTY_ELF) tools/elf2native/main.go $(ELF2NATIVE_SOURCES) kernel/loader/native.go kernel/loader/native_encode.go $(STACKFRAMES_SOURCES)
	@$(STACKFRAMES) $(TTY_ELF)
	$(BUILD_ENV) go run ./tools/elf2native $(TTY_ELF) $@

$(NETD_ELF): $(call go_deps,./userspace/cmd/netd) tinygo/targets/goos-userspace-amd64.json userspace/runtime/amd64.ld $(INIT_RUNTIME)
	@mkdir -p $(OUT_DIR)/userspace
	$(BUILD_ENV) tools/tinygo.sh build $(TINYGO_TAGS) -target=tinygo/targets/goos-userspace-amd64.json -opt=$(OPT) -no-debug -o $@ ./userspace/cmd/netd

$(NETD_IMAGE): $(NETD_ELF) tools/elf2native/main.go $(ELF2NATIVE_SOURCES) kernel/loader/native.go kernel/loader/native_encode.go $(STACKFRAMES_SOURCES)
	@$(STACKFRAMES) $(NETD_ELF)
	$(BUILD_ENV) go run ./tools/elf2native $(NETD_ELF) $@

$(RESOLVED_ELF): $(call go_deps,./userspace/cmd/resolved) tinygo/targets/goos-userspace-amd64.json userspace/runtime/amd64.ld $(INIT_RUNTIME)
	@mkdir -p $(OUT_DIR)/userspace
	$(BUILD_ENV) tools/tinygo.sh build $(TINYGO_TAGS) -target=tinygo/targets/goos-userspace-amd64.json -opt=$(OPT) -no-debug -o $@ ./userspace/cmd/resolved

$(RESOLVED_IMAGE): $(RESOLVED_ELF) tools/elf2native/main.go $(ELF2NATIVE_SOURCES) kernel/loader/native.go kernel/loader/native_encode.go $(STACKFRAMES_SOURCES)
	@$(STACKFRAMES) $(RESOLVED_ELF)
	$(BUILD_ENV) go run ./tools/elf2native $(RESOLVED_ELF) $@

$(LINUXSOCKD_ELF): $(call go_deps,./userspace/cmd/linuxsockd) tinygo/targets/goos-userspace-amd64.json userspace/runtime/amd64.ld $(INIT_RUNTIME)
	@mkdir -p $(OUT_DIR)/userspace
	$(BUILD_ENV) tools/tinygo.sh build $(TINYGO_TAGS) -target=tinygo/targets/goos-userspace-amd64.json -opt=$(OPT) -no-debug -o $@ ./userspace/cmd/linuxsockd

$(LINUXSOCKD_IMAGE): $(LINUXSOCKD_ELF) tools/elf2native/main.go $(ELF2NATIVE_SOURCES) kernel/loader/native.go kernel/loader/native_encode.go $(STACKFRAMES_SOURCES)
	@$(STACKFRAMES) $(LINUXSOCKD_ELF)
	$(BUILD_ENV) go run ./tools/elf2native $(LINUXSOCKD_ELF) $@

$(VIRTIO_NET_ELF): $(call go_deps,./userspace/cmd/virtio-net) tinygo/targets/goos-userspace-amd64.json userspace/runtime/amd64.ld $(INIT_RUNTIME)
	@mkdir -p $(OUT_DIR)/userspace
	$(BUILD_ENV) tools/tinygo.sh build $(TINYGO_TAGS) -target=tinygo/targets/goos-userspace-amd64.json -opt=$(OPT) -no-debug -o $@ ./userspace/cmd/virtio-net

$(VIRTIO_NET_IMAGE): $(VIRTIO_NET_ELF) tools/elf2native/main.go $(ELF2NATIVE_SOURCES) kernel/loader/native.go kernel/loader/native_encode.go $(STACKFRAMES_SOURCES)
	@$(STACKFRAMES) $(VIRTIO_NET_ELF)
	$(BUILD_ENV) go run ./tools/elf2native $(VIRTIO_NET_ELF) $@

# Both SSH services use the private crypto/SSH source tree. No installed
# toolchain or module-cache sources are modified by this build.
SSH_ROOT := $(BUILD_DIR)/toolchains/ssh
SSH_ROOT_STAMP := $(SSH_ROOT)/.stamp
SSH_COMPAT_SOURCES := $(TLS_COMPAT_SOURCES) $(wildcard tools/sshcompat/*.go tools/sshcompat/*.txt)
$(SSH_ROOT_STAMP): $(SSH_COMPAT_SOURCES)
	@mkdir -p $(dir $(SSH_ROOT))
	$(BUILD_ENV) sh tools/prepare-compat.sh ssh $(SSH_ROOT) $(CACHE_DIR)

$(REMOTED_ELF) $(REMOTED_WORKER_ELF): $(wildcard userspace/sshserver/*.go userspace/runtime/arena/*.go)

$(REMOTED_ELF): $(call go_deps,./userspace/cmd/remoted) $(SSH_ROOT_STAMP) tools/build-ssh.sh tinygo/targets/goos-userspace-amd64.json userspace/runtime/amd64.ld $(INIT_RUNTIME)
	@mkdir -p $(dir $@)
	$(BUILD_ENV) GOOS_BUILD_CACHE=$(abspath $(CACHE_DIR)) COMPAT_ROOT=$(abspath $(SSH_ROOT)) sh tools/build-ssh.sh $@ ./userspace/cmd/remoted '$(BUILD_TAGS)' $(OPT)

$(REMOTED_WORKER_ELF): $(call go_deps,./userspace/cmd/remoted-worker) $(SSH_ROOT_STAMP) tools/build-ssh.sh tinygo/targets/goos-userspace-amd64.json userspace/runtime/amd64.ld $(INIT_RUNTIME)
	@mkdir -p $(dir $@)
	$(BUILD_ENV) GOOS_BUILD_CACHE=$(abspath $(CACHE_DIR)) COMPAT_ROOT=$(abspath $(SSH_ROOT)) sh tools/build-ssh.sh $@ ./userspace/cmd/remoted-worker '$(BUILD_TAGS)' $(OPT)

$(SFTPD_ELF): $(call go_deps,./userspace/cmd/sftpd) tinygo/targets/goos-userspace-amd64.json userspace/runtime/amd64.ld $(INIT_RUNTIME)
	@mkdir -p $(dir $@)
	$(BUILD_ENV) tools/tinygo.sh build $(TINYGO_TAGS) -target=tinygo/targets/goos-userspace-amd64.json -opt=$(OPT) -no-debug -o $@ ./userspace/cmd/sftpd

$(SFTPD_IMAGE): $(SFTPD_ELF) tools/elf2native/main.go $(ELF2NATIVE_SOURCES) kernel/loader/native.go kernel/loader/native_encode.go $(STACKFRAMES_SOURCES)
	@$(STACKFRAMES) $(SFTPD_ELF)
	$(BUILD_ENV) go run ./tools/elf2native $(SFTPD_ELF) $@

$(REMOTED_IMAGE) $(REMOTED_WORKER_IMAGE): %: %.elf tools/elf2native/main.go $(ELF2NATIVE_SOURCES) kernel/loader/native.go kernel/loader/native_encode.go $(STACKFRAMES_SOURCES)
	@$(STACKFRAMES) $<
	$(BUILD_ENV) go run ./tools/elf2native $< $@

$(SERVICE_IMAGE): tools/service-image/main.go kernel/loader/native.go kernel/loader/native_encode.go kernel/mm/vm/permissions.go
	@mkdir -p $(OUT_DIR)/userspace
	$(BUILD_ENV) go run ./tools/service-image $@

INITRAMFS_FLAGS = $(if $(filter 1,$(VALIDATION)),-validation)
INITRAMFS_INPUTS = $(INIT_IMAGE) $(SERVICE_IMAGE) $(VFS_IMAGE) $(SHELL_IMAGE) $(BLOCK_IMAGE) $(VIRTIO_BLOCK_IMAGE) $(TTY_IMAGE) $(FAT32_IMAGE) $(EXT4_IMAGE) $(COMMAND_DIR) $(COMMAND_INDEX)

# The archive holds what boots before there is a volume and what recovery
# runs without one; the rest of the system is installed on the volume
# (ADR 0175). The recovery archive is the same with the request for recovery
# mode added.
RECOVERY_COMMANDS := cat cp df echo edit fsck-fat ls mkdir mount mv pwd rm stat touch write
INITRAMFS_COMMANDS := $(RECOVERY_COMMANDS) $(if $(filter 1,$(VALIDATION)),ps)
INITRAMFS_DEPS := $(filter-out $(COMMAND_DIR),$(INITRAMFS_INPUTS)) $(addprefix $(COMMAND_DIR)/,$(INITRAMFS_COMMANDS)) $(wildcard tools/initramfs/*.go) $(call go_host_deps,./tools/initramfs) $(call go_host_dirs,./tools/initramfs)

initramfs: $(INITRAMFS)

$(INITRAMFS): $(INITRAMFS_DEPS)
	@mkdir -p $(dir $@)
	$(BUILD_ENV) go run ./tools/initramfs $(INITRAMFS_FLAGS) $(INITRAMFS_INPUTS) $@

$(RECOVERY_INITRAMFS): $(INITRAMFS_DEPS)
	@mkdir -p $(dir $@)
	$(BUILD_ENV) go run ./tools/initramfs $(INITRAMFS_FLAGS) -force-recovery $(INITRAMFS_INPUTS) $@

# The installed system as a directory tree and as a volume image. Both are
# written in name order. LINUX_EXTRA adds files under /system/linux;
# LINUX_APPS_DIR copies a host directory into /apps.
system-tree: $(SYSTEM_TREE)
system-image: $(SYSTEM_IMAGE) iso

define system_tree_digest
if test -d '$(SYSTEM_TREE)'; then find '$(SYSTEM_TREE)' \( -type d -o -type f \) -print | LC_ALL=C sort | while IFS= read -r file; do if test -d "$$file"; then printf 'd %s\n' "$$file"; else printf 'f %s ' "$$file"; shasum -a 256 "$$file"; fi; done; else printf '%s\n' missing; fi
endef

$(SYSTEM_TREE_INPUTS): FORCE $$(SYSTEM_TREE_SOURCES) $$(SYSTEM_TREE_SOURCE_DIRS) security/ca-source.pem $(SYSTEM_CA_SOURCE) $(SYSTEM_TRUST_KEY_SOURCE)
	@set -e; mkdir -p $(dir $@); tmp='$@.tmp'; { printf '%s\n' 'SYSTEM_CA_SOURCE=$(SYSTEM_CA_SOURCE)' 'SYSTEM_TRUST_UPDATE_KEY=$(SYSTEM_TRUST_KEY_SOURCE)' 'SYSTEM_TRUST_UPDATE_URL=$(SYSTEM_TRUST_URL)' 'LINUX_EXTRA=$(LINUX_EXTRA)' 'LINUX_APPS_DIR=$(LINUX_APPS_DIR)'; for file in $(filter-out FORCE,$(SYSTEM_TREE_SOURCES)) security/ca-source.pem "$(SYSTEM_CA_SOURCE)" "$(SYSTEM_TRUST_KEY_SOURCE)"; do printf 'source %s ' "$$file"; shasum -a 256 "$$file"; done; extras='$(LINUX_EXTRA)'; saved_ifs=$$IFS; IFS=:; set -f; for file in $$extras; do if test -n "$$file"; then printf 'extra %s ' "$$file"; shasum -a 256 "$$file"; fi; done; set +f; IFS=$$saved_ifs; if test -n '$(LINUX_APPS_DIR)'; then find '$(LINUX_APPS_DIR)' \( -type d -o -type f \) -print | LC_ALL=C sort | while IFS= read -r file; do if test -d "$$file"; then printf 'app-dir %s\n' "$$file"; else printf 'app-file %s ' "$$file"; shasum -a 256 "$$file"; fi; done; fi; } > "$$tmp"; if test -f '$@' && cmp -s "$$tmp" '$@'; then rm -f "$$tmp"; else mv "$$tmp" '$@'; fi

$(SYSTEM_TREE_STATE): FORCE
	@set -e; mkdir -p $(dir $@); tmp='$@.tmp'; { $(system_tree_digest); } > "$$tmp"; if test -f '$@' && cmp -s "$$tmp" '$@'; then rm -f "$$tmp"; else mv "$$tmp" '$@'; fi

$(SYSTEM_TREE): $(SYSTEM_TREE_INPUTS) $(SYSTEM_TREE_STATE) $(SHELL_IMAGE) $(CONFIG_IMAGE) $(LOG_IMAGE) $(NETD_IMAGE) $(VIRTIO_NET_IMAGE) $(RESOLVED_IMAGE) $(LINUXSOCKD_IMAGE) $(REMOTED_IMAGE) $(REMOTED_WORKER_IMAGE) $(SFTPD_IMAGE) $(IDENTITYD_IMAGE) $(COMMAND_IMAGES) $(COMMAND_INDEX)
	@$(if $(strip $(VALIDATION_CA_BUNDLE)),true,$(BUILD_ENV) go run ./tools/truststore -check security/ca-source.pem security/ca-certificates.pem)
	@$(BUILD_ENV) SYSTEM_CA_BUNDLE='$(SYSTEM_CA_SOURCE)' SYSTEM_TRUST_UPDATE_KEY='$(SYSTEM_TRUST_KEY_SOURCE)' SYSTEM_TRUST_UPDATE_URL='$(SYSTEM_TRUST_URL)' LINUX_EXTRA='$(LINUX_EXTRA)' LINUX_APPS_DIR='$(LINUX_APPS_DIR)' go run ./tools/sysimage $(SHELL_IMAGE) $(CONFIG_IMAGE) $(LOG_IMAGE) $(NETD_IMAGE) $(VIRTIO_NET_IMAGE) $(RESOLVED_IMAGE) $(LINUXSOCKD_IMAGE) $(REMOTED_IMAGE) $(REMOTED_WORKER_IMAGE) $(SFTPD_IMAGE) $(IDENTITYD_IMAGE) $(COMMAND_DIR) $(COMMAND_INDEX) $@
	@set -e; tmp='$(SYSTEM_TREE_STATE).tmp'; { $(system_tree_digest); } > "$$tmp"; mv "$$tmp" '$(SYSTEM_TREE_STATE)'; touch '$@'

$(SYSTEM_IMAGE): $(SYSTEM_TREE) $$(SYSTEM_IMAGE_SOURCES)
	@mkdir -p $(dir $@)
	@rm -f $@
	@$(BUILD_ENV) go run ./tools/mkfat32 -new -size auto -tree $(SYSTEM_TREE) $@
	@printf 'built %s (GoOS %s)\n' '$@' '$(VERSION)'

# disk installs the system on a new DISK and refuses one that exists;
# disk-overwrite replaces it, data and all. run and run-gui make DISK only
# when it is missing, and never change one that is there.
DISK_VARIANT = HZ=$(HZ);DIAG=$(DIAG);VALIDATION=$(VALIDATION);VFS_PROBE=$(VFS_PROBE);VFS_RUNTIME=$(VFS_RUNTIME);OPT=$(OPT)
DISK_ASSOCIATE ?= 0
DISK_UPDATE = $(BUILD_ENV) go run ./tools/mkfat32 -update -variant '$(DISK_VARIANT)' $(if $(filter 1,$(DISK_ASSOCIATE)),-associate)
INSTALLED_SERVICES := shell config log netd virtio-net resolved linuxsockd remoted remoted-worker sftpd

.PHONY: $(addprefix dev-service-,$(INSTALLED_SERVICES)) $(addprefix dev-command-,$(COMMANDS)) disk-update test-incremental
$(addprefix dev-service-,$(INSTALLED_SERVICES)): dev-service-%: $(OUT_DIR)/userspace/%
	@$(DISK_UPDATE) -put $<:/system/services/$* $(DISK)

$(addprefix dev-command-,$(COMMANDS)): dev-command-%: $(COMMAND_DIR)/% $(COMMAND_INDEX)
	@$(DISK_UPDATE) -put $<:/system/bin/$* -put $(COMMAND_INDEX):/system/commands $(DISK)

disk-update: system-tree
	@$(DISK_UPDATE) -tree $(SYSTEM_TREE) $(DISK)

test-incremental:
	python3 tests/build/incremental.py

# Independent make processes against one build directory (tools/rootlock).
# CONCURRENCY_ITERATIONS repeats the light scenarios.
.PHONY: test-build-concurrency
test-build-concurrency:
	$(BUILD_ENV) go test -count=1 ./tools/rootlock
	python3 tests/build/concurrency.py

disk: system-tree
	@$(BUILD_ENV) go run ./tools/mkfat32 -new -variant '$(DISK_VARIANT)' -size auto -tree $(SYSTEM_TREE) $(DISK)
	@printf 'installed GoOS %s on %s\n' '$(VERSION)' '$(DISK)'

disk-overwrite: system-tree
	@rm -f $(DISK)
	@$(BUILD_ENV) go run ./tools/mkfat32 -new -variant '$(DISK_VARIANT)' -size auto -tree $(SYSTEM_TREE) $(DISK)
	@printf 'installed GoOS %s on %s, replacing what was there\n' '$(VERSION)' '$(DISK)'

run-disk:
	@if [ -e '$(DISK)' ]; then printf 'using %s as it is\n' '$(DISK)'; else $(MAKE) --no-print-directory disk; fi

# A disposable installed disk for one QEMU test, made afresh every time.
test-disk: system-tree
	@test -n '$(TEST_DISK)' || { echo 'TEST_DISK is required' >&2; exit 2; }
	@rm -f $(TEST_DISK)
	@$(BUILD_ENV) go run ./tools/mkfat32 -new -size auto -tree $(SYSTEM_TREE) $(TEST_DISK)

# tools/mkiso writes both images from their inputs alone, with fixed names,
# serial number, and SOURCE_DATE_EPOCH timestamps, so a clean rebuild is
# byte-identical (ADR 0086).
$(EFI_IMAGE): $(KERNEL).checked $(INITRAMFS) $(wildcard tools/mkiso/*.go) $(MKISO_SOURCES)
	@mkdir -p $(dir $@)
	@$(BUILD_ENV) SOURCE_DATE_EPOCH=$(SOURCE_DATE_EPOCH) go run ./tools/mkiso esp $(KERNEL) $(INITRAMFS) $@

iso: $(ISO)

$(VARIANT_ISO): $(EFI_IMAGE) $(KERNEL) $(INITRAMFS) $(wildcard tools/mkiso/*.go) $(MKISO_SOURCES)
	@$(BUILD_ENV) SOURCE_DATE_EPOCH=$(SOURCE_DATE_EPOCH) go run ./tools/mkiso iso $(EFI_IMAGE) $(KERNEL) $(INITRAMFS) $@
	@test -s $@

recovery-iso: $(RECOVERY_ISO)

$(RECOVERY_EFI_IMAGE): $(KERNEL).checked $(RECOVERY_INITRAMFS) $(wildcard tools/mkiso/*.go) $(MKISO_SOURCES)
	@mkdir -p $(dir $@)
	@$(BUILD_ENV) SOURCE_DATE_EPOCH=$(SOURCE_DATE_EPOCH) go run ./tools/mkiso esp $(KERNEL) $(RECOVERY_INITRAMFS) $@

$(RECOVERY_ISO): $(RECOVERY_EFI_IMAGE) $(KERNEL) $(RECOVERY_INITRAMFS) $(wildcard tools/mkiso/*.go) $(MKISO_SOURCES)
	@$(BUILD_ENV) SOURCE_DATE_EPOCH=$(SOURCE_DATE_EPOCH) go run ./tools/mkiso iso $(RECOVERY_EFI_IMAGE) $(KERNEL) $(RECOVERY_INITRAMFS) $@
	@printf 'built %s (GoOS %s, recovery)\n' '$@' '$(VERSION)'

# build/goos-x86_64.iso is always the most recently requested configuration;
# build/config/build names it, and its variant directory, for the test harnesses.
$(ISO): $(VARIANT_ISO) FORCE
	@cmp -s $(VARIANT_ISO) $@ || cp $(VARIANT_ISO) $@
	@mkdir -p $(dir $(BUILD_CONFIG))
	@printf '%s\n' '$(HZ) $(DIAG) $(VALIDATION) $(OPT) $(notdir $(OUT_DIR))' >$(BUILD_CONFIG)
	@printf 'built %s (GoOS %s, %s)\n' '$@' '$(VERSION)' '$(notdir $(OUT_DIR))'

RUN_TARGET = $(if $(filter 1,$(RECOVERY)),recovery-iso,iso)

run: $(RUN_TARGET) run-disk
	$(QEMU) $(QEMU_FLAGS) -cdrom $(RUN_ISO)

run-gui: $(RUN_TARGET) run-disk
	$(QEMU) $(QEMU_GUI_FLAGS) -cdrom $(RUN_ISO)

run-debug: $(RUN_TARGET) run-disk
	$(QEMU) $(QEMU_FLAGS) -s -S -cdrom $(RUN_ISO)

test: test-unit test-integration test-security

test-all:
	$(MAKE) test
	$(MAKE) test-identity-core
	$(MAKE) test-identity-persist
	$(MAKE) test-identity-vm
	$(MAKE) test-identity-crash
	$(MAKE) test-identity-session-vm
	$(MAKE) test-unix-metadata-unit
	$(MAKE) test-unix-metadata-vm
	$(MAKE) test-ext4-xattr-unit
	$(MAKE) test-ext4-xattr-fixtures
	$(MAKE) test-ext4-xattr-vm
	$(MAKE) test-ext4-xattr-mutations
	$(MAKE) test-ext4-xattr-roundtrip
	$(MAKE) test-ext4-orphan-unit
	$(MAKE) test-ext4-orphan-fixtures
	$(MAKE) test-ext4-orphan-vm
	$(MAKE) test-ext4-orphan-mutations
	$(MAKE) test-ext4-orphan-roundtrip
	$(MAKE) test-ext4-uninit-unit
	$(MAKE) test-ext4-uninit-fixtures
	$(MAKE) test-ext4-uninit-vm
	$(MAKE) test-ext4-uninit-mutations
	$(MAKE) test-ext4-uninit-roundtrip
	$(MAKE) test-ext4-sparse-super2-unit
	$(MAKE) test-ext4-sparse-super2-fixtures
	$(MAKE) test-ext4-sparse-super2-vm
	$(MAKE) test-ext4-sparse-super2-mutations
	$(MAKE) test-ext4-sparse-super2-roundtrip
	$(MAKE) test-ext4-large-dir-unit
	$(MAKE) test-ext4-large-dir-fixtures
	$(MAKE) test-ext4-large-dir-mutations
	$(MAKE) test-ext4-large-dir-vm
	$(MAKE) test-ext4-large-dir-roundtrip
	$(MAKE) lint
	$(MAKE) docs
	$(MAKE) test-incremental
	$(MAKE) test-crypto-frames
	$(MAKE) test-ext4-mutations
	$(MAKE) test-ext4-stress
	$(MAKE) test-ext4-concurrency
	$(MAKE) test-memory
	$(MAKE) test-boot
	$(MAKE) test-vfs-serial
	$(MAKE) test-lscpu
	$(MAKE) test-smp
	$(MAKE) test-native-threads
	$(MAKE) test-thread-gc
	$(MAKE) test-thread-allocator
	$(MAKE) test-goroutine-compiler
	$(MAKE) test-goroutines
	$(MAKE) test-goroutine-gc
	$(MAKE) test-goroutine-io
	$(MAKE) test-goroutine-panic
	$(MAKE) test-system-boot
	$(MAKE) test-ext4-rw
	$(MAKE) test-network
	$(MAKE) test-tls
	$(MAKE) test-remote
	$(MAKE) test-trust-update
	$(MAKE) test-linux-boot
	$(MAKE) test-linux-aslr
	$(MAKE) test-linux-tty
	$(MAKE) test-console-gui
	$(MAKE) test-stress STRESS_RUNS=2

# The release gate (0.1.1 specification §7). The reproducible-build test runs
# first: it cleans build/ and builds the ISO twice, which also proves that a
# clean build succeeds. Everything else then runs against that tree. Timing
# benchmarks are not a gate: they depend on the host (ADR 0085).
release-check:
	$(MAKE) test-reproducible
	$(MAKE) lint
	$(MAKE) docs
	$(MAKE) test
	$(MAKE) test-identity-core
	$(MAKE) test-identity-persist
	$(MAKE) test-identity-vm
	$(MAKE) test-identity-crash
	$(MAKE) test-identity-session-vm
	$(MAKE) test-unix-metadata-unit
	$(MAKE) test-unix-metadata-vm
	$(MAKE) test-ext4-xattr-unit
	$(MAKE) test-ext4-xattr-fixtures
	$(MAKE) test-ext4-xattr-vm
	$(MAKE) test-ext4-xattr-mutations
	$(MAKE) test-ext4-xattr-roundtrip
	$(MAKE) test-ext4-orphan-unit
	$(MAKE) test-ext4-orphan-fixtures
	$(MAKE) test-ext4-orphan-vm
	$(MAKE) test-ext4-orphan-mutations
	$(MAKE) test-ext4-orphan-roundtrip
	$(MAKE) test-ext4-uninit-unit
	$(MAKE) test-ext4-uninit-fixtures
	$(MAKE) test-ext4-uninit-vm
	$(MAKE) test-ext4-uninit-mutations
	$(MAKE) test-ext4-uninit-roundtrip
	$(MAKE) test-ext4-sparse-super2-unit
	$(MAKE) test-ext4-sparse-super2-fixtures
	$(MAKE) test-ext4-sparse-super2-vm
	$(MAKE) test-ext4-sparse-super2-mutations
	$(MAKE) test-ext4-sparse-super2-roundtrip
	$(MAKE) test-ext4-large-dir-unit
	$(MAKE) test-ext4-large-dir-fixtures
	$(MAKE) test-ext4-large-dir-mutations
	$(MAKE) test-ext4-large-dir-vm
	$(MAKE) test-ext4-large-dir-roundtrip
	$(MAKE) test-incremental
	$(MAKE) test-crypto-frames
	$(MAKE) test-storage-stress
	$(MAKE) test-ext4-mutations
	$(MAKE) test-ext4-stress
	$(MAKE) test-ext4-concurrency
	$(MAKE) iso
	@tests/release/check.sh $(OUT_DIR) $(ISO)
	$(MAKE) test-memory
	$(MAKE) test-boot
	$(MAKE) test-vfs-serial
	$(MAKE) test-lscpu
	$(MAKE) test-smp
	$(MAKE) test-native-threads
	$(MAKE) test-thread-gc
	$(MAKE) test-thread-allocator
	$(MAKE) test-goroutine-compiler
	$(MAKE) test-goroutines
	$(MAKE) test-goroutine-gc
	$(MAKE) test-goroutine-io
	$(MAKE) test-goroutine-panic
	$(MAKE) test-system-boot
	$(MAKE) test-ext4-rw
	$(MAKE) test-ext4-read-restart
	$(MAKE) test-network
	$(MAKE) test-tls
	$(MAKE) test-remote
	$(MAKE) test-trust-update
	$(MAKE) test-linux-boot
	$(MAKE) test-linux-aslr
	$(MAKE) test-linux-tty
	$(MAKE) test-console-gui
	$(MAKE) test-stress STRESS_RUNS=2
	@tests/release/check.sh $(OUT_DIR) $(ISO)

test-unit:
	$(BUILD_ENV) go test ./...
	$(BUILD_ENV) go test -tags goos_diag ./kernel/diag
	$(BUILD_ENV) go test -tags goos_hz100 ./kernel/clock
	$(BUILD_ENV) go test -tags goos_hz1000 ./kernel/clock
	$(BUILD_ENV) go test -tags goos_validation ./kernel/lock

# The concurrency tests under the race detector (ADR 0187, ADR 0189): handle
# tables, channels, and the Linux tables shared the way processors share
# them, the wait tables with the deadline index they keep, and the log ring
# its writers append to at once.
test-race:
	$(BUILD_ENV) go test -race -run 'Race|Ways|Busy|Holder|TwoProcesses|ConcurrentFileIO' ./kernel/handle ./kernel/ipc ./kernel/compat/linux
	$(BUILD_ENV) go test -race ./kernel/deadline ./kernel/sched ./kernel/wait ./kernel/process ./kernel/klog
	$(BUILD_ENV) go test -race -short ./userspace/runtime/arena

test-integration: kernel
	@tests/integration/kernel_artifact.sh $(KERNEL)

test-security:
	$(BUILD_ENV) go test ./internal/capability ./kernel/device ./kernel/executable ./kernel/handle ./kernel/initramfs ./kernel/ipc ./kernel/kcall ./kernel/loader ./kernel/mm/vm ./kernel/pci ./kernel/process ./kernel/ramfs ./kernel/shmem ./kernel/stream ./kernel/tty ./kernel/vfs ./userspace/block ./userspace/exec ./userspace/ext4 ./userspace/ext4vol ./userspace/fat32 ./userspace/fsproto ./userspace/init ./userspace/netapi ./userspace/netdev ./userspace/network ./userspace/partition ./userspace/runtime/sys ./userspace/shell ./userspace/startup ./userspace/dns ./userspace/dnsq ./userspace/dnsstub ./userspace/dnstcp ./userspace/dnswire ./userspace/tcpupstream ./userspace/udpapi ./userspace/udpserve ./userspace/upstream ./userspace/vfs ./tools/stackframes ./userspace/cryptosys ./userspace/tlsclient ./userspace/fetch ./tools/truststore ./tools/sysimage ./tools/cryptocompat ./tools/tlscompat ./tools/tlsfixture ./tools/tlspeer ./userspace/truststore ./userspace/truststate ./userspace/trustupdate ./tools/trustfixture ./tools/trustpeer ./tools/trustscan ./userspace/remoteapi ./userspace/remotepolicy ./userspace/remoteservice ./userspace/sftp ./userspace/sshserver ./userspace/runtime/arena ./userspace/tcpdispatch ./tools/sshcompat ./userspace/identity ./userspace/identityproto ./userspace/identityd

# Identity core (ADR 0233): host tests for the identity store, codec, and
# service dispatch/persistence, plus the SSH key-authorization handshake (proof
# of possession stays in the pinned SSH library; the callback only authorizes).
# The handshake tests need the sshcompat build tag and prepared module.
.PHONY: test-identity-core
test-identity-core: $(SSH_ROOT_STAMP)
	$(BUILD_ENV) go test -count=1 ./userspace/identity ./userspace/identityproto ./userspace/identityd
	$(BUILD_ENV) go test -modfile=$(SSH_ROOT)/go.mod -tags=goos_sshcompat -count=1 ./userspace/sshserver

# Real FAT32 persistence fault gate (FIX §6.2): identityd persistence driven
# against the real fat32 filesystem with device-boundary fault injection at the
# flush and replace steps. Host-only; the native crash/reboot scenario is
# test-identity-vm.
.PHONY: test-identity-persist
test-identity-persist:
	$(BUILD_ENV) go test -count=1 ./userspace/identityd

# Native identity lifecycle/security gate (FIX §6.3): boots a disposable disk
# and exercises provision, mutation, restart, reboot, scope denial, untrusted
# launch denial, and corrupt-DB recovery.
.PHONY: test-identity-vm
test-identity-vm:
	@$(MAKE) --no-print-directory iso VALIDATION=1
	@$(MAKE) --no-print-directory test-disk VALIDATION=1 TEST_DISK=$(BUILD_DIR)/identity-virtio-blk.img
	@MEMORY=$(MEMORY) tests/boot/identity.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/identity-virtio-blk.img

# Real QEMU crash-at-save gate (FIX §6.2): boots a disposable disk, commits a
# durable mutation, then SIGKILLs the guest (no graceful reboot) and re-boots
# the same image, asserting the DB loads to a valid committed state, never
# corrupt or unavailable.
.PHONY: test-identity-crash
test-identity-crash:
	@$(MAKE) --no-print-directory iso VALIDATION=1
	@$(MAKE) --no-print-directory test-disk VALIDATION=1 TEST_DISK=$(BUILD_DIR)/identity-crash-virtio-blk.img
	@MEMORY=$(MEMORY) tests/boot/identity_crash.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/identity-crash-virtio-blk.img

# The storage stress test (ADR 0102): the model-based FAT32 workload at a
# larger scale than the default suite, and the host FAT checker over volumes
# the filesystem built.
test-storage-stress: test-fat32-stress

# The FAT32 format (ADR 0102, ADR 0112): every geometry, Unicode names,
# timestamps, the corruption corpus, and interoperability with the host's FAT
# tools where they exist. The stress variant adds 128-512 KiB clusters, a
# 1 GiB and a 4 GiB - 1 file on a sparse host file, thousands of seeded
# corruptions, and a directory of 8000 long names.
test-fat32:
	$(BUILD_ENV) go test -count=1 ./userspace/fat32

# The ext4 reader and its read-only volume adapter (ADR 0220, ADR 0221):
# every pinned Linux-built fixture against its manifest, the feature
# matrix, and the corruption corpus. The stress variant flips bytes in 3000
# damaged images instead of 60.
test-ext4-unit:
	$(BUILD_ENV) go test -count=1 ./userspace/ext4 ./userspace/ext4vol ./userspace/fsdetect ./userspace/volume ./tools/diskcompose

.PHONY: test-ext4-concurrency test-ext4-read-equivalence test-ext4-read-restart

test-ext4-read-equivalence:
	$(BUILD_ENV) go test -count=1 -timeout 5m ./tools/ext4equivalence/...

test-ext4-concurrency: test-ext4-read-equivalence
	# TestXattrCrashCuts runs 80 deterministic recovery/verifyVolume cuts and is
	# not a concurrency test; under the race detector it alone outlasts the
	# package timeout. It stays in test-ext4-unit and test-ext4-xattr-unit, and
	# its exported cuts are checked independently by test-ext4-xattr-mutations.
	$(BUILD_ENV) go test -race -count=1 -timeout 60m -skip '^TestXattrCrashCuts$$' ./userspace/ext4 ./userspace/cmd/ext4

test-ext4-mutations:
	$(BUILD_ENV) tools/ext4fixture/check-mutations.sh

test-ext4-stress:
	$(BUILD_ENV) GOOS_STORAGE_STRESS=1 go test -count=1 -timeout 60m -run 'RandomMetadataDamage|PowerCutRecovery|PowerCutBatched|TestXattrCrashCuts|TestAcceptanceXattrSharedCrashCuts' ./userspace/ext4

test-partitions:
	$(BUILD_ENV) go test -count=1 ./userspace/partition ./userspace/block ./internal/imagefixture

test-fat32-stress:
	$(BUILD_ENV) GOOS_STORAGE_STRESS=1 go test -count=1 -timeout 60m ./userspace/fat32

test-boot:
	@sh tests/boot/qemu_boot_test.sh
	@$(MAKE) --no-print-directory iso VALIDATION=1
	@$(MAKE) --no-print-directory recovery-iso VALIDATION=1
	@$(MAKE) --no-print-directory test-disk VALIDATION=1 TEST_DISK=$(BUILD_DIR)/boot-test-virtio-blk.img
	@MEMORY=$(MEMORY) tests/boot/qemu_boot.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/boot-test-virtio-blk.img

# The serial VFS (VFS_RUNTIME=serial) is the fallback for the goroutine VFS
# (ADR 0204), so every boot check runs against it too.
.PHONY: test-vfs-serial
test-vfs-serial:
	@$(MAKE) --no-print-directory test-boot VFS_RUNTIME=serial

# The reclaimable native heap (ADR 0201): the allocator and collector model on
# the host, then one guest that runs memreclaim, a double free, heap
# exhaustion, and a long VFS run. The report is build/reports/memory.txt.
test-memory:
	@tests/boot/leak_round_test.sh
	$(BUILD_ENV) go test -count=1 ./userspace/runtime/arena
	$(BUILD_ENV) go test -race -count=1 -short ./userspace/runtime/arena
	@$(MAKE) --no-print-directory iso VALIDATION=1
	@$(MAKE) --no-print-directory test-disk VALIDATION=1 TEST_DISK=$(BUILD_DIR)/memory-test.img
	@MEMORY=$(MEMORY) tests/boot/memory.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/memory-test.img

# Allocator measurements (docs/development/testing.md). None is a gate and
# none runs another test. bench-allocator times the host benchmarks of the
# heap against ALLOCATOR_BASELINE, each ALLOCATOR_REVISIONS NAME=REV, and
# each ALLOCATOR_VARIANTS NAME=SIZES size-class table, ALLOCATOR_RUNS runs
# each, with no guest. bench-allocator-guest boots
# one validation guest that only records allocator profiles and page counts,
# under the label LABEL. allocator-report renders whatever of both exists as
# build/reports/allocator-optimization.md, and the baseline alone as
# build/reports/allocator-baseline.md.
ALLOCATOR_BASELINE ?= 80402ada809bf5eb605755f3e58ca9b9bf6e886d
ALLOCATOR_RUNS ?= 5
ALLOCATOR_BENCHTIME ?= 1s
ALLOCATOR_BENCH ?= .
ALLOCATOR_VARIANTS ?=
ALLOCATOR_REVISIONS ?=
LABEL ?= current

bench-allocator:
	@mkdir -p $(BUILD_DIR)/reports
	$(BUILD_ENV) go run ./tools/allocreport bench -baseline $(ALLOCATOR_BASELINE) -count $(ALLOCATOR_RUNS) \
		-benchtime $(ALLOCATOR_BENCHTIME) -bench '$(ALLOCATOR_BENCH)' $(foreach v,$(ALLOCATOR_VARIANTS),-variant $(v)) $(foreach r,$(ALLOCATOR_REVISIONS),-revision $(r)) \
		-out $(BUILD_DIR)/reports/allocator-bench.json
	@$(MAKE) --no-print-directory allocator-report

bench-allocator-guest:
	@$(MAKE) --no-print-directory iso VALIDATION=1
	@$(MAKE) --no-print-directory test-disk VALIDATION=1 TEST_DISK=$(BUILD_DIR)/allocator-test.img
	@LABEL=$(LABEL) MEMORY=$(MEMORY) tests/boot/allocator.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/allocator-test.img

allocator-report:
	@mkdir -p $(BUILD_DIR)/reports
	$(BUILD_ENV) go run ./tools/allocreport report \
		$(if $(wildcard $(BUILD_DIR)/reports/allocator-bench.json),-bench $(BUILD_DIR)/reports/allocator-bench.json) \
		$(foreach g,$(sort $(wildcard $(BUILD_DIR)/reports/allocator-guest-baseline.txt)) $(filter-out %-baseline.txt,$(sort $(wildcard $(BUILD_DIR)/reports/allocator-guest-*.txt))),-guest $(g)) \
		-out $(BUILD_DIR)/reports/allocator-optimization.md
	$(BUILD_ENV) go run ./tools/allocreport report -title 'Native allocator baseline' -trees baseline \
		$(if $(wildcard $(BUILD_DIR)/reports/allocator-bench.json),-bench $(BUILD_DIR)/reports/allocator-bench.json) \
		$(if $(wildcard $(BUILD_DIR)/reports/allocator-guest-baseline.txt),-guest $(BUILD_DIR)/reports/allocator-guest-baseline.txt) \
		-out $(BUILD_DIR)/reports/allocator-baseline.md
	@echo $(BUILD_DIR)/reports/allocator-optimization.md $(BUILD_DIR)/reports/allocator-baseline.md

test-lscpu: iso
	@$(MAKE) --no-print-directory test-disk TEST_DISK=$(BUILD_DIR)/lscpu-test.img
	@MEMORY=$(MEMORY) tests/boot/lscpu.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/lscpu-test.img

# SMP (docs/kernel/smp.md): one validation guest with four processors runs
# every processor at once. SMP_MATRIX=1 adds one-, two-, and eight-processor
# boots of the same scenario. The other boot targets take SMP=N as well.
SMP_MATRIX ?= 0

test-smp:
	@$(MAKE) --no-print-directory iso VALIDATION=1
	@$(MAKE) --no-print-directory test-disk VALIDATION=1 TEST_DISK=$(BUILD_DIR)/smp-test.img
	@MEMORY=$(MEMORY) tests/boot/smp.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/smp-test.img
	@if [ "$(SMP_MATRIX)" = 1 ]; then \
		for cpus in 1 2 8; do \
			$(MAKE) --no-print-directory test-disk VALIDATION=1 TEST_DISK=$(BUILD_DIR)/smp-test.img && \
			MEMORY=$(MEMORY) SMP=$$cpus CPUS=$$cpus tests/boot/smp.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/smp-test.img || exit 1; \
		done; \
	fi

# Native threads (ADR 0203), one validation guest with four processors each:
# test-native-threads checks threads, joins, exit codes, the task quota, and
# faults; test-thread-gc the roots of every thread, collections they ask
# for at once, and collections while a thread is held inside a region
# transition; test-thread-allocator the thread caches, the collection goal,
# idle collections, and allocation near the page quota (ADR 0205), with
# their host model and race tests. bench-thread-allocator only measures:
# allocation with the heap lock alone and with thread caches on 1, 2, 4, and
# 8 threads, on eight processors, into build/reports/thread-allocator.md.
THREAD_SMP ?= 4
BENCH_SMP ?= 8
THREAD_ALLOCATOR_TESTS = Owned|Stray|Window|Cache|Batch|Remote|Automatic|Abandoned|Goal|Retention|Idle|Fold|PageRecord

test-native-threads:
	@$(MAKE) --no-print-directory iso VALIDATION=1
	@$(MAKE) --no-print-directory test-disk VALIDATION=1 TEST_DISK=$(BUILD_DIR)/threads-test.img
	@SUITE=native SMP=$(THREAD_SMP) MEMORY=$(MEMORY) tests/boot/threads.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/threads-test.img

test-thread-gc:
	@$(MAKE) --no-print-directory iso VALIDATION=1
	@$(MAKE) --no-print-directory test-disk VALIDATION=1 TEST_DISK=$(BUILD_DIR)/threads-test.img
	@SUITE=gc SMP=$(THREAD_SMP) MEMORY=$(MEMORY) tests/boot/threads.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/threads-test.img

test-thread-allocator:
	$(BUILD_ENV) go test -count=1 -run '$(THREAD_ALLOCATOR_TESTS)' ./userspace/runtime/arena
	$(BUILD_ENV) go test -race -count=1 -run '$(THREAD_ALLOCATOR_TESTS)' ./userspace/runtime/arena
	@$(MAKE) --no-print-directory iso VALIDATION=1
	@$(MAKE) --no-print-directory test-disk VALIDATION=1 TEST_DISK=$(BUILD_DIR)/threads-test.img
	@SUITE=allocator SMP=$(THREAD_SMP) MEMORY=$(MEMORY) tests/boot/threads.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/threads-test.img

bench-thread-allocator:
	@$(MAKE) --no-print-directory iso VALIDATION=1
	@$(MAKE) --no-print-directory test-disk VALIDATION=1 TEST_DISK=$(BUILD_DIR)/threads-test.img
	@SUITE=bench SMP=$(BENCH_SMP) MEMORY=$(MEMORY) tests/boot/threads.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/threads-test.img

# The installed system and recovery boot (ADR 0175): a normal boot from an
# installed disk, a reboot of it with storage faults, forced recovery, and
# recovery for a missing disk and each way the installed system can be unusable.
test-system-boot:
	@$(MAKE) --no-print-directory iso VALIDATION=1
	@$(MAKE) --no-print-directory recovery-iso system-tree VALIDATION=1
	@MEMORY=$(MEMORY) tests/boot/system.sh $(ISO) $(OVMF_CODE)

# Additional volumes (ADR 0222): a configured ext4 mount at boot, shell
# mount and umount, the refusals of the mount policy, and one instance
# replaced while the others keep serving.
test-volumes:
	@$(MAKE) --no-print-directory iso system-tree VALIDATION=1
	@MEMORY=$(MEMORY) tests/boot/volumes.sh $(ISO) $(OVMF_CODE)

# Read-write additional volumes (ADR 0226): ext4 mounted read-write from the
# configuration and the shell, writes, refusals, a killed instance recovered
# from its journal, a Linux program (abi-probe ext4-rw), the VFS, the block
# service and the driver restarted under both volumes with held descriptors
# revoked, the full crash budget left afterwards, and a clean unmount. The
# partitions the guest wrote are then checked by the GoOS reader and recovery
# and by the pinned e2fsck, which needs docker (DOCKER_FLAGS as for
# test-ext4-mutations).
test-ext4-rw:
	@$(MAKE) --no-print-directory iso system-tree VALIDATION=1
	@MEMORY=$(MEMORY) tests/boot/ext4-rw.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/ext4-rw
	@$(BUILD_ENV) GOOS_EXT4_GUEST=$(abspath $(BUILD_DIR)/ext4-rw) go test -count=1 -run '^TestGuestImages$$' ./userspace/ext4vol
	@tools/ext4fixture/check-guest-images.sh $(BUILD_DIR)/ext4-rw

# Identity/session/creation gate (ADR 0234): boots an ext4 volume, admits an
# account with a high UID/GID over SSH, and verifies the files it creates carry
# that ownership in the guest (Linux stat) and on the host (pinned debugfs).
.PHONY: test-identity-session-vm
test-identity-session-vm:
	@$(MAKE) --no-print-directory iso system-tree VALIDATION=1
	@MEMORY=$(MEMORY) tests/boot/identity-session.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/identity-session
	@tools/ext4fixture/check-identity-session.sh $(BUILD_DIR)/identity-session

.PHONY: test-unix-metadata-unit test-unix-metadata-vm
# M6 Unix metadata mutation (ADR 0235): host proof of the codec, VFS
# authorization, ext4 transaction/no-op/checksum/crash cuts, SFTP through the
# VFS on a real ext4 image, Linux ABI constants/routes, FAT32/RAMFS fallback
# and native command parsing.
test-unix-metadata-unit:
	$(BUILD_ENV) go test -count=1 ./kernel/ramfs ./kernel/vfs ./kernel/compat/linux ./kernel/compat/linux/abi ./userspace/fsproto ./userspace/ext4 ./userspace/ext4vol ./userspace/fat32 ./userspace/vfs ./userspace/sftp ./userspace/commands ./userspace/identityproto ./userspace/identityd ./tools/commands ./userspace/bin/chmod ./userspace/bin/chgrp ./userspace/bin/chown/internal/resolve

# M6 guest interoperability gate: native chmod/chown/chgrp plus Linux
# metadata behavior on a real ext4 partition, then pinned debugfs/e2fsck -fn.
test-unix-metadata-vm:
	@$(MAKE) --no-print-directory iso system-tree VALIDATION=1
	@MEMORY=$(MEMORY) tests/boot/unix-metadata.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/unix-metadata
	@tools/ext4fixture/check-unix-metadata.sh $(BUILD_DIR)/unix-metadata

.PHONY: test-ext4-xattr-unit test-ext4-xattr-fixtures test-ext4-xattr-vm test-ext4-xattr-mutations test-ext4-xattr-roundtrip
# M7 extended attribute writer (ADR 0236): host proof of name/flag rules,
# inode-body and external placement, checksums and hashes, shared-block
# copy-on-write, reference counts and free, ENOSPC rollback, crash cuts,
# namespace authority, fsproto/GVF1 codecs, Linux ABI and native command.
test-ext4-xattr-unit:
	$(BUILD_ENV) go test -count=1 ./kernel/ramfs ./kernel/vfs ./kernel/compat/linux ./kernel/compat/linux/abi ./userspace/fsproto ./userspace/ext4 ./userspace/ext4vol ./userspace/vfs ./userspace/commands ./tools/commands ./userspace/bin/xattr ./userspace/cmd/init ./userspace/linux

# Pinned xattr-mixed and xattr-shared fixtures: e2fsck -fn, raw headers and
# values, and the Linux-created shared block with reference count 2.
test-ext4-xattr-fixtures:
	tools/ext4fixture/check-xattr-fixture.sh

# M7 guest interoperability gate: native xattr commands and abi-probe xattr
# on real ext4 partitions, shared-block COW and free, clean unmount, then
# pinned debugfs and e2fsck -fn on the extracted partitions.
test-ext4-xattr-vm:
	@$(MAKE) --no-print-directory iso system-tree VALIDATION=1
	@MEMORY=$(MEMORY) tests/boot/ext4-xattr.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/ext4-xattr
	@tools/ext4fixture/check-xattr.sh $(BUILD_DIR)/ext4-xattr

# Exported xattr-mutated and crash-cut images checked independently by
# pinned e2fsprogs: clean images with e2fsck -fn, crash cuts replayed with
# e2fsck -fy and compared with GoOS recovery.
test-ext4-xattr-mutations:
	$(BUILD_ENV) tools/ext4fixture/check-xattr-mutations.sh

# Linux 6.12 -> GoOS -> Linux 6.12 -> GoOS xattr round trip with pinned
# debugfs and e2fsck -fn at every clean handoff.
test-ext4-xattr-roundtrip:
	@$(MAKE) --no-print-directory iso system-tree VALIDATION=1
	@MEMORY=$(MEMORY) tests/boot/ext4-xattr-roundtrip.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/ext4-xattr-roundtrip

.PHONY: test-ext4-orphan-unit test-ext4-orphan-fixtures test-ext4-orphan-mutations test-ext4-orphan-vm test-ext4-orphan-roundtrip
# M8a orphan_file writer (ADR 0237): host proof of format, mount state,
# open-unlinked and pin lifetime, truncate recovery, exhaustion/fallback,
# malformed references, power cuts and repeated replay.
test-ext4-orphan-unit:
	$(BUILD_ENV) go test -count=1 -timeout 20m -run '^(TestQAOrphan|TestFeatureMatrix|TestNegotiateOrder|TestSuperblockRefusals|TestReadOnlyFeaturesMountReadOnly|TestReadOnlyWhitelistIsOwnerSerial)' ./userspace/ext4 ./userspace/ext4vol ./userspace/cmd/ext4

# Pinned orphan-clean, orphan-dirty, orphan-classic and orphan-small images:
# raw orphan blocks, features, e2fsck -fn and e2fsck -fy replay on copies.
test-ext4-orphan-fixtures:
	tools/ext4fixture/check-orphan-fixture.sh

# Exported orphan-mutated and crash-cut images checked independently by
# pinned e2fsprogs: clean e2fsck -fn, crash replay -fy and recovered -fn.
test-ext4-orphan-mutations:
	$(BUILD_ENV) tools/ext4fixture/check-orphan-mutations.sh

# M8a guest interoperability gate: GoOS handles orphan_file, open-unlinked
# handles and native namespace workloads on real partitions, then pinned
# debugfs/e2fsck -fn inspect the clean extracted images.
test-ext4-orphan-vm:
	@$(MAKE) --no-print-directory iso system-tree VALIDATION=1
	@MEMORY=$(MEMORY) tests/boot/ext4-orphan.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/ext4-orphan
	@tools/ext4fixture/check-orphan.sh $(BUILD_DIR)/ext4-orphan

# Linux 6.12 -> GoOS -> Linux 6.12 -> GoOS orphan_file handoff with pinned
# debugfs and e2fsck -fn at every clean boundary.
test-ext4-orphan-roundtrip:
	@$(MAKE) --no-print-directory iso system-tree VALIDATION=1
	@MEMORY=$(MEMORY) tests/boot/ext4-orphan-roundtrip.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/ext4-orphan-roundtrip

.PHONY: test-ext4-uninit-unit test-ext4-uninit-fixtures test-ext4-uninit-mutations test-ext4-uninit-vm test-ext4-uninit-roundtrip
# M8b GDT_CSUM/CRC16 writer (ADR 0238): negotiation, CRC16 vectors, lazy
# group flags and bitmaps, first-use allocation, stale inode safety, journal
# checksum refusals, ENOSPC/credits rollback and deterministic crash cuts.
test-ext4-uninit-unit:
	$(BUILD_ENV) go test -count=1 -timeout 20m -run '^(TestQAUninit.*|TestFeatureMatrix(Document|Unique)|TestNegotiateOrder|TestSuperblockRefusals|TestCheckerAcceptsFixtures|TestStatus|TestWritableMountRefused|TestMutationNeedsWritableMount|TestAcceptanceXattrReadOnlyAndNoPromotion|TestQAOrphanGateCombinations|TestGroupDescriptorChecks|TestBitmapChecksum|TestJournalFeatureValidation)$$' ./userspace/ext4 ./userspace/ext4vol ./userspace/cmd/ext4

# Pinned uninit-32, uninit-wide, uninit-control, uninit-orphan and
# uninit-seed fixtures: raw profiles, real lazy flags, geometry, e2fsck -fn.
test-ext4-uninit-fixtures:
	tools/ext4fixture/check-uninit-fixture.sh

# Exported GDT_CSUM clean and deterministic crash-cut images checked by
# pinned e2fsprogs: e2fsck -fn clean, -fy on a copy of the raw cut, debugfs
# tree equality and repeated recovery.
test-ext4-uninit-mutations:
	$(BUILD_ENV) tools/ext4fixture/check-uninit-mutations.sh

# M8b guest interoperability gate: GoOS first-use allocation on 32-byte and
# 128-byte GDT_CSUM partitions plus metadata_csum control, then pinned
# debugfs/e2fsck -fn on the clean extracted images.
test-ext4-uninit-vm:
	@$(MAKE) --no-print-directory iso system-tree VALIDATION=1
	@MEMORY=$(MEMORY) tests/boot/ext4-uninit.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/ext4-uninit
	@tools/ext4fixture/check-uninit.sh $(BUILD_DIR)/ext4-uninit

# Linux 6.12 -> GoOS -> Linux 6.12 -> GoOS uninit_bg handoff, then a raw
# dirty GoOS cut recovered by GoOS and e2fsck, with pinned checkers at each
# clean boundary.
test-ext4-uninit-roundtrip:
	@$(MAKE) --no-print-directory iso system-tree VALIDATION=1
	@MEMORY=$(MEMORY) tests/boot/ext4-uninit-roundtrip.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/ext4-uninit-roundtrip

.PHONY: test-ext4-sparse-super2-unit test-ext4-sparse-super2-fixtures test-ext4-sparse-super2-mutations test-ext4-sparse-super2-vm test-ext4-sparse-super2-roundtrip
# M8c sparse_super2 writer: negotiation on CRC32C and GDT_CSUM-only profiles,
# explicit slot validation, placement/reserved spans, allocator safety, lazy
# groups, backup identity, crash cuts and rollback.
test-ext4-sparse-super2-unit:
	$(BUILD_ENV) go test -count=1 -timeout 20m -run '^(TestQASparseSuper2.*|TestQAUninit.*|TestFeatureMatrix(Document|Unique)|TestNegotiateOrder|TestSuperblockRefusals|TestCheckerAcceptsFixtures|TestStatus|TestWritableMountRefused|TestMutationNeedsWritableMount|TestAcceptanceXattrReadOnlyAndNoPromotion|TestQAOrphanGateCombinations|TestGroupDescriptorChecks|TestBitmapChecksum|TestJournalFeatureValidation)$$' ./userspace/ext4 ./userspace/ext4vol ./userspace/cmd/ext4

# Pinned sparse2-single/pair/zero/one/two-diff/both/nonsparse/flex/orphan
# fixtures plus the reused sparse-super2 controls: raw independent geometry,
# placement, backup copies, checksums, lazy flags, journal and e2fsck -fn.
test-ext4-sparse-super2-fixtures:
	tools/ext4fixture/check-sparse-super2-fixture.sh

# Exported sparse_super2 clean and deterministic crash-cut images checked by
# pinned e2fsprogs: e2fsck -fn clean, -fy replay of disposable copies, debugfs
# tree equality, repeated recovery, explicit backup recovery and negative
# wrong-location/no-backup controls.
test-ext4-sparse-super2-mutations:
	$(BUILD_ENV) tools/ext4fixture/check-sparse-super2-mutations.sh

# M8c guest interoperability gate: GoOS create/write/rename/truncate/unlink/
# sync/clean unmount/RO remount and Linux abi-probe on existing CRC32C/GDT
# sparse-super2, explicit outside-classic backup and zero-backup lazy controls;
# extracted partitions checked by pinned e2fsprogs/debugfs.
test-ext4-sparse-super2-vm:
	@$(MAKE) --no-print-directory iso system-tree VALIDATION=1
	@MEMORY=$(MEMORY) tests/boot/ext4-sparse-super2.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/ext4-sparse-super2
	@tools/ext4fixture/check-sparse-super2.sh $(BUILD_DIR)/ext4-sparse-super2

# Linux 6.12 -> GoOS -> Linux 6.12 -> GoOS sparse_super2 handoff on both
# profiles with real lazy-group first-use transitions, then a raw dirty GoOS
# cut preserved, recovered and cleanly remounted; pinned checkers at each
# clean boundary and explicit backup recovery controls.
test-ext4-sparse-super2-roundtrip:
	@$(MAKE) --no-print-directory iso system-tree VALIDATION=1
	@MEMORY=$(MEMORY) tests/boot/ext4-sparse-super2-roundtrip.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/ext4-sparse-super2-roundtrip
	@tools/ext4fixture/check-sparse-super2-handoff-transitions.sh $(BUILD_DIR)/ext4-sparse-super2-roundtrip

.PHONY: test-ext4-large-dir-unit test-ext4-large-dir-fixtures test-ext4-large-dir-mutations test-ext4-large-dir-vm test-ext4-large-dir-roundtrip
# M8d deeper HTree writer and large_dir (ADR 0240): synthetic depth-0/1/2
# trees, split/cascade/root transitions, hash/collision continuation,
# deep CRUD/prefetch/remount, ENOSPC/credit/read/write rollback, crash
# cuts, malformed trees and 10k/100k host workloads.
test-ext4-large-dir-unit:
	$(BUILD_ENV) go test -count=1 -timeout 60m -run '^(TestQALargeDir.*|TestQAUninitNegotiationTable|TestQASparseSuper2NegotiationTable|TestFeatureMatrix(Document|Unique)|TestNegotiateOrder|TestHashVariants|TestIndexedDirectoryLookup|TestReadDirCursor|TestPrefetch.*|TestIndexedDirectory|TestLinearDirectoryBecomesIndexed|TestReadDirSurvivesEviction)$$' ./userspace/ext4 ./userspace/ext4vol ./userspace/cmd/ext4

# Pinned signed hash/deep corpus plus fresh explicit-feature large_dir and
# unsigned-hash fixtures checked with Alpine e2fsprogs 1.47.2
# (mke2fs -O none,<features>, e2fsck -fyD/-fn, debugfs htree_dump).
test-ext4-large-dir-fixtures:
	tools/ext4fixture/check-large-dir-fixture.sh

# Exported clean depth-0/1/2 and CRC16 images plus deterministic
# commit/checkpoint crash cuts checked by pinned e2fsck/debugfs and the
# independent raw Python validator, followed by negative controls.
test-ext4-large-dir-mutations:
	$(BUILD_ENV) tools/ext4fixture/check-large-dir-mutations.sh
	$(BUILD_ENV) tools/ext4fixture/check-large-dir-mutations-negative.sh

# GoOS QEMU functional gate on a host-generated depth-2 large_dir tree:
# create/delete/rename in the deep directory, Linux abi-probe ext4-rw,
# read-only remount, clean unmount, extracted partition checked by pinned
# e2fsprogs/debugfs.
test-ext4-large-dir-vm:
	@$(MAKE) --no-print-directory iso system-tree VALIDATION=1
	@mkdir -p $(BUILD_DIR)
	@GOOS_EXT4_LARGE_DIR_VM_IMAGE=$(abspath $(BUILD_DIR)/ext4-large-dir-vm.img) $(BUILD_ENV) go test -count=1 -run '^TestQALargeDirVMImage$$' ./userspace/ext4
	@MEMORY=$(MEMORY) tests/boot/ext4-large-dir.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/ext4-large-dir $(abspath $(BUILD_DIR)/ext4-large-dir-vm.img)
	@tools/ext4fixture/check-large-dir.sh $(BUILD_DIR)/ext4-large-dir

# Linux 6.12 -> GoOS -> Linux 6.12 -> GoOS handoff on a depth-2 large_dir
# tree, then a raw dirty GoOS cut preserved and recovered, with pinned
# e2fsck -fn/debugfs at every clean boundary.
test-ext4-large-dir-roundtrip:
	@$(MAKE) --no-print-directory iso system-tree VALIDATION=1
	@mkdir -p $(BUILD_DIR)
	@GOOS_EXT4_LARGE_DIR_VM_IMAGE=$(abspath $(BUILD_DIR)/ext4-large-dir-roundtrip-base.img) $(BUILD_ENV) go test -count=1 -run '^TestQALargeDirVMImage$$' ./userspace/ext4
	@MEMORY=$(MEMORY) tests/boot/ext4-large-dir-roundtrip.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/ext4-large-dir-roundtrip $(abspath $(BUILD_DIR)/ext4-large-dir-roundtrip-base.img)

test-ext4-read-restart:
	@$(MAKE) --no-print-directory iso system-tree VALIDATION=1 EXT4_RESTART_GATE=1
	@EXT4_ACTIVE_RESTART=1 MEMORY=$(MEMORY) SMP=4 tests/boot/ext4-rw.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/ext4-read-restart
	@$(BUILD_ENV) GOOS_EXT4_GUEST=$(abspath $(BUILD_DIR)/ext4-read-restart) go test -count=1 -run '^TestGuestImages$$' ./userspace/ext4vol
	@tools/ext4fixture/check-guest-images.sh $(BUILD_DIR)/ext4-read-restart

.PHONY: bench-ext4-large-dir
# M8d host real-file-backed 10k/100k workload evidence: fresh explicit-
# feature images (12000/110000 inodes), tools/ext4dirbench five rounds
# each with 15-byte names, recording timing and resource/read counters.
# Timing is host evidence (not KVM) and is not part of release-check.
bench-ext4-large-dir:
	$(BUILD_ENV) tools/ext4fixture/run-large-dir-bench.sh $(if $(BENCH_OUT),$(BENCH_OUT),)

# The network gate (ADR 0190, 0191): DHCP and ping on QEMU user networking
# with a driver replacement, two guests on a private stream backend, and a
# boot without a network function, each from its own disposable disk.
test-network:
	@$(MAKE) --no-print-directory iso system-tree VALIDATION=1
	@MEMORY=$(MEMORY) SMP=$(or $(SMP),1) tests/boot/network.sh $(ISO) $(OVMF_CODE)

# The Linux sockets gate (ADR 0210): netprobe, BusyBox nc, wget and httpd,
# and curl on a validation guest against tools/netpeer, with the network
# driver, netd and linuxsockd killed under open sockets. The caller supplies
# the pinned static BusyBox and curl; the gate checks their SHA-256.
#   make test-linux-network BUSYBOX=/path/to/busybox CURL=/path/to/curl
test-linux-network:
	@test -n "$(BUSYBOX)" && test -f "$(BUSYBOX)" || { echo "BUSYBOX=/path/to/static/busybox is required" >&2; exit 2; }
	@test -n "$(CURL)" && test -f "$(CURL)" || { echo "CURL=/path/to/static/curl is required" >&2; exit 2; }
	@tools/linuxfixture/check-static.sh "$(BUSYBOX)" "$(CURL)"
	@$(MAKE) --no-print-directory iso system-tree VALIDATION=1 LINUX_EXTRA=$(abspath $(BUSYBOX)):$(abspath $(CURL))
	@MEMORY=$(MEMORY) SMP=$(or $(SMP),1) LINUX_NETWORK_SCENARIOS="$(LINUX_NETWORK_SCENARIOS)" STRESS_COUNT="$(STRESS_COUNT)" \
		tests/boot/linux_network.sh $(ISO) $(OVMF_CODE) $(abspath $(BUSYBOX)) $(abspath $(CURL))

# Crypto feasibility reports stay in ignored build scratch output. A failed dependency
# does not prevent native execution of the independently built probes.
CRYPTO_WORK ?=
CRYPTO_FRAMES_WORK ?=
CRYPTO_COMPAT ?= 0
.PHONY: crypto-check test-crypto-frames test-crypto
crypto-check: $(if $(filter 1,$(CRYPTO_COMPAT)),$(CRYPTO_ROOT_STAMP))
	@set -eu; work='$(CRYPTO_WORK)'; if [ -z "$$work" ]; then \
		work=$$($(BUILD_ENV) go run ./tools/scratch goos-crypto.); \
	fi; mkdir -p "$$work"; work=$$(cd "$$work" && pwd -P); \
	$(BUILD_ENV) GOOS_BUILD_CACHE=$(abspath $(CACHE_DIR)) BUILD_TAGS='$(BUILD_TAGS) goos_validation' OPT=$(OPT) CRYPTO_COMPAT=$(CRYPTO_COMPAT) COMPAT_ROOT=$(abspath $(CRYPTO_ROOT)) sh tools/crypto-check.sh "$$work"

test-crypto-frames: $(CRYPTO_ROOT_STAMP)
	@set -eu; work='$(CRYPTO_FRAMES_WORK)'; if [ -z "$$work" ]; then \
		work=$$($(BUILD_ENV) go run ./tools/scratch goos-crypto-frames.); \
	fi; mkdir -p "$$work"; work=$$(cd "$$work" && pwd -P); \
	$(BUILD_ENV) GOOS_BUILD_CACHE=$(abspath $(CACHE_DIR)) BUILD_TAGS='$(BUILD_TAGS) goos_validation' OPT=$(OPT) COMPAT_ROOT=$(abspath $(CRYPTO_ROOT)) sh tools/crypto-frames-check.sh "$$work"

test-crypto: $(if $(filter 1,$(CRYPTO_COMPAT)),$(CRYPTO_ROOT_STAMP))
	@$(MAKE) --no-print-directory iso system-tree VALIDATION=1
	@set -eu; work='$(CRYPTO_WORK)'; if [ -z "$$work" ]; then \
		work=$$($(BUILD_ENV) go run ./tools/scratch goos-crypto.); \
	fi; mkdir -p "$$work"; work=$$(cd "$$work" && pwd -P); \
	status=0; $(BUILD_ENV) GOOS_BUILD_CACHE=$(abspath $(CACHE_DIR)) BUILD_TAGS='$(BUILD_TAGS) goos_validation' OPT=$(OPT) CRYPTO_COMPAT=$(CRYPTO_COMPAT) COMPAT_ROOT=$(abspath $(CRYPTO_ROOT)) sh tools/crypto-check.sh "$$work" || status=1; \
	MEMORY=$(MEMORY) SMP=$(or $(SMP),1) sh tests/boot/crypto.sh "$$work" $(ISO) $(OVMF_CODE) $(BUILD_DIR)/variants/hz$(HZ)$(if $(filter 1,$(DIAG)),-diag)-validation-opt$(OPT)/system || status=1; \
	exit $$status

.PHONY: trust-store test-tls
trust-store:
	@$(BUILD_ENV) go run ./tools/truststore -check security/ca-source.pem security/ca-certificates.pem

test-tls:
	@$(MAKE) --no-print-directory iso system-tree VALIDATION=1 VALIDATION_CA_BUNDLE=tools/tlsfixture/testdata/root-cert.pem
	@MEMORY=$(MEMORY) SMP=$(or $(SMP),1) sh tests/boot/tls.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/variants/hz$(HZ)$(if $(filter 1,$(DIAG)),-diag)-validation-opt$(OPT)/system

.PHONY: test-remote
# The SSH gate uses exactly two sequential boots of one disposable disk.
# The script consumes the completed build; it never rebuilds native images.
test-remote:
	@$(MAKE) --no-print-directory iso system-tree VALIDATION=1
	@MEMORY=$(MEMORY) SMP=$(or $(SMP),1) sh tests/boot/remote.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/variants/hz$(HZ)$(if $(filter 1,$(DIAG)),-diag)-validation-opt$(OPT)/system

test-console-gui:
	@$(MAKE) --no-print-directory iso VALIDATION=1
	@$(MAKE) --no-print-directory test-disk VALIDATION=1 LINUX_EXTRA=$(if $(NANO),$(abspath $(NANO))) TEST_DISK=$(BUILD_DIR)/console-gui-virtio-blk.img
	@MEMORY=$(MEMORY) tests/boot/console_gui.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/console-gui-virtio-blk.img "$(if $(NANO),$(shell printf '%s' '$(notdir $(NANO))' | sed 's/./& /g'))"

STRESS_RUNS ?= 4
STRESS_JOBS ?= 4
STRESS_ROUNDS ?= 15

test-stress: iso system-tree
	@MEMORY=$(MEMORY) SYSTEM_TREE=$(SYSTEM_TREE) tests/boot/stress_matrix.sh $(ISO) $(OVMF_CODE) $(STRESS_RUNS) $(STRESS_JOBS) $(STRESS_ROUNDS)

# Builds the ISO twice from a clean build/ and compares every artifact (ADR
# 0086). It cleans build/ itself, keeping only disks, logs, and reports.
test-reproducible:
	@MAKE='$(MAKE)' tests/build/reproducible.sh

LATENCY_REPEATS ?= 10

test-latency: iso
	@$(MAKE) --no-print-directory test-disk TEST_DISK=$(BUILD_DIR)/latency-virtio-blk.img
	@MEMORY=$(MEMORY) LATENCY_REPEATS=$(LATENCY_REPEATS) tests/boot/latency.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/latency-virtio-blk.img

MICROBENCH_REPEATS ?= 5

# In-guest microbenchmarks (ADR 0085): context switch, IPC, and VFS reads
# measured in a booted system.
test-microbench: iso
	@$(MAKE) --no-print-directory test-disk TEST_DISK=$(BUILD_DIR)/microbench-virtio-blk.img
	@MEMORY=$(MEMORY) MICROBENCH_REPEATS=$(MICROBENCH_REPEATS) tests/boot/microbench.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/microbench-virtio-blk.img

test-performance: test-microbench
	@mkdir -p $(BUILD_DIR)/reports
	@$(BUILD_ENV) go test -run '^$$' -bench BenchmarkAllocateFree -benchmem ./kernel/mm/pmm | tee $(BUILD_DIR)/reports/page-allocation.txt
	@$(BUILD_ENV) go test -run '^$$' -bench BenchmarkChannelPingPong -benchmem ./kernel/ipc | tee $(BUILD_DIR)/reports/ipc-ping-pong.txt
	@$(BUILD_ENV) go test -run '^$$' -bench BenchmarkSharedPagePayloadAccess -benchmem ./kernel/shmem | tee $(BUILD_DIR)/reports/shared-memory.txt
	@$(BUILD_ENV) go test -run '^$$' -bench BenchmarkStreamRoundTrip -benchmem ./kernel/stream | tee $(BUILD_DIR)/reports/stream-roundtrip.txt
	@$(BUILD_ENV) go test -run '^$$' -bench BenchmarkMetadataCreateUnlink -benchmem ./kernel/ramfs | tee $(BUILD_DIR)/reports/ramfs-metadata.txt
	@$(BUILD_ENV) go test -run '^$$' -bench 'Benchmark.*Resolve' -benchmem ./kernel/vfs | tee $(BUILD_DIR)/reports/vfs-resolve.txt

lint:
	$(BUILD_ENV) go vet ./...
	@unformatted=$$(find . \( -path ./build -o -path ./.claude -o -path ./.git \) -prune -o -name '*.go' -print | xargs gofmt -l); \
		test -z "$$unformatted" || { echo "$$unformatted"; exit 1; }
	@tests/lint/unsafe_boundary.sh --self-test >/dev/null
	@tests/lint/unsafe_boundary.sh
	@tests/lint/no_kernel_lock.sh --self-test >/dev/null
	@tests/lint/no_kernel_lock.sh

fmt:
	gofmt -w $$(find . -name '*.go' -not -path './build/*')

docs:
	@test -f README.md
	@test -f docs/architecture/overview.md
	@test -f docs/architecture/processes.md
	@test -f docs/kernel/native-images.md
	@test -f docs/architecture/capabilities.md
	@test -f docs/architecture/identity.md
	@test -f docs/architecture/ipc.md
	@test -f docs/userspace/tty.md
	@test -f docs/userspace/ramfs.md
	@test -f docs/userspace/vfs.md
	@test -f docs/userspace/init.md
	@test -f docs/userspace/shell.md
	@test -f docs/userspace/configuration.md
	@test -f docs/userspace/storage.md
	@test -f docs/kernel/streams.md
	@test -f docs/development/testing.md
	@test -f docs/adr/0072-per-process-resource-quotas.md
	@test -f docs/adr/0073-persistent-log-service.md
	@test -f docs/adr/0074-typed-configuration-service.md
	@test -f docs/adr/0075-interrupt-driven-console.md
	@test -f docs/adr/0076-components-consult-configuration.md
	@test -f docs/adr/0077-refusing-a-volume-without-losing-the-system.md
	@test -f docs/adr/0078-restarting-the-storage-driver.md
	@test -f docs/adr/0079-command-help-and-diagnostics.md
	@test -f docs/adr/0080-commands-as-separate-images.md
	@test -f docs/adr/0081-shared-read-only-image-pages.md
	@test -f docs/adr/0082-userspace-terminal-service.md
	@test -f docs/adr/0083-user-stack-guard-pages.md
	@test -f docs/adr/0084-filesystems-out-of-the-normal-kernel.md
	@test -f docs/adr/0085-in-guest-microbenchmarks.md
	@test -f docs/adr/0086-pinned-toolchain-and-reproducible-builds.md
	@test -f docs/adr/0087-bounded-boot-archive.md
	@test -f docs/adr/0088-stack-guard-gap-and-frame-bound.md
	@test -f docs/adr/0089-terminal-output-and-session-restart.md
	@test -f docs/adr/0090-speed-optimised-builds.md
	@test -f docs/adr/0091-guarded-boot-stack-and-double-fault-stack.md
	@test -f docs/adr/0092-acpi-power-off.md
	@test -f docs/releases/0.1.0.md
	@test -f docs/releases/0.1.1.md
	@test -f docs/releases/0.1.2.md
	@test -f docs/adr/0093-executable-image-launch-authority.md
	@test -f docs/adr/0094-debug-console-capability-policy.md
	@test -f docs/adr/0095-userspace-runtime-and-unsafe-boundary.md
	@test -f docs/adr/0096-separate-fat32-filesystem-service.md
	@test -f docs/adr/0220-ext4-read-only-core-and-feature-contract.md
	@test -f docs/adr/0221-ext4-read-only-volume-adapter.md
	@test -f docs/adr/0222-filesystem-volume-instances.md
	@test -f docs/adr/0224-ext4-mutation-engine-and-transaction-staging.md
	@test -f docs/adr/0230-generation-safe-vfs-component-cache.md
	@test -f docs/adr/0231-ext4-readdir-inode-prefetch.md
	@test -f docs/adr/0232-ext4-parallel-read-execution.md
	@test -f docs/adr/0233-identity-account-core.md
	@test -f docs/adr/0234-session-credentials-creation-metadata.md
	@test -f docs/adr/0240-ext4-deep-htree-large-dir.md
	@test -f docs/userspace/ext4.md
	@test -f docs/development/ext4-feature-matrix.md
	@test -f docs/development/ext4-reference-versions.md
	@test -f docs/adr/0097-executable-objects.md
	@test -f docs/adr/0098-file-cache-between-vfs-and-filesystem-service.md
	@test -f docs/adr/0099-restartable-vfs.md
	@test -f docs/adr/0100-config-and-log-service-restart.md
	@test -f docs/adr/0101-restartable-block-service.md
	@test -f docs/releases/0.1.3.md
	@test -f docs/adr/0102-scalable-fat32.md
	@test -f docs/adr/0103-physical-memory-beyond-the-first-gib.md
	@test -f docs/adr/0104-native-virtual-memory-regions.md
	@test -f docs/adr/0105-page-backed-ramfs.md
	@test -f docs/adr/0106-lazily-loaded-executables.md
	@test -f docs/adr/0107-bulk-io-through-shared-memory.md
	@test -f docs/adr/0108-non-blocking-executable-preparation.md
	@test -f docs/adr/0109-variable-length-startup-object.md
	@test -f docs/adr/0110-native-name-and-path-limits.md
	@test -f docs/adr/0111-bounded-dynamic-registries.md
	@test -f docs/adr/0112-fat32-interoperability.md
	@test -f docs/adr/0115-partition-layer-and-block-slices.md
	@test -f docs/adr/0124-foreground-raw-terminal-mode-and-tui-input.md
	@test -f docs/adr/0125-independent-serial-and-framebuffer-consoles.md
	@test -f docs/userspace/file-manager.md
	@test -f docs/releases/0.1.6.md
	@test -f docs/adr/0126-native-filesystem-metadata.md
	@test -f docs/adr/0127-filesystem-capacity-and-mount-enumeration.md
	@test -f docs/adr/0128-bounded-terminal-cell-tui.md
	@test -f docs/adr/0129-safe-native-file-replacement.md
	@test -f docs/adr/0130-application-launch-and-nested-foreground.md
	@test -f docs/adr/0131-bounded-native-text-editor.md
	@test -f docs/userspace/tui.md
	@test -f docs/userspace/viewer.md
	@test -f docs/userspace/editor.md
	@test -f docs/releases/0.1.7.md
	@test -f docs/development/adding-command.md
	@test -f docs/adr/0069-discoverable-mounts.md
	@test -f docs/adr/0070-read-only-system-image-mount.md
	@test -f docs/adr/0071-persistent-volume-layout.md
	@test -f docs/adr/0009-native-kernel-call-abi.md
	@test -f docs/adr/0010-process-aware-userspace-scheduling.md
	@test -f docs/adr/0011-native-image-format.md
	@test -f docs/adr/0012-versioned-typed-ipc.md
	@test -f docs/adr/0013-shared-memory-objects.md
	@test -f docs/adr/0015-restartable-ipc-waits.md
	@test -f docs/adr/0016-userspace-tty-service.md
	@test -f docs/adr/0017-bounded-ramfs.md
	@test -f docs/adr/0018-userspace-vfs.md
	@test -f docs/adr/0019-bounded-init-supervision.md
	@test -f docs/adr/0020-uefi-initramfs-and-process-exit-events.md
	@test -f docs/adr/0021-pid1-lifecycle-control-plane.md
	@test -f docs/adr/0022-initramfs-executable-spawn.md
	@test -f docs/adr/0023-freestanding-tinygo-pid1.md
	@test -f docs/adr/0024-spawn-capability-manifests.md
	@test -f docs/adr/0025-native-shell-console-session.md
	@test -f docs/adr/0026-shell-vfs-session.md
	@test -f docs/adr/0027-native-coreutils-exec.md
	@test -f docs/adr/0028-generation-safe-task-ids-and-process-wait.md
	@test -f docs/adr/0029-process-handles-and-native-wait.md
	@test -f docs/adr/0030-bounded-system-path-native-exec.md
	@test -f docs/adr/0031-versioned-native-process-startup.md
	@test -f docs/adr/0032-native-argv-environment-and-base-utilities.md
	@test -f docs/adr/0033-bounded-block-service-protocol.md
	@test -f docs/adr/0034-capability-scoped-pci-driver-bootstrap.md
	@test -f docs/adr/0035-userspace-virtio-block-data-path.md
	@test -f docs/adr/0036-bounded-fat32-vfs-mount.md
	@test -f docs/adr/0037-explicit-standard-error-handle.md
	@test -f docs/adr/0038-explicit-standard-input-handle.md
	@test -f docs/adr/0039-bounded-standard-input-consumer.md
	@test -f docs/adr/0040-capability-protected-byte-streams.md
	@test -f docs/adr/0041-native-two-stage-pipelines.md
	@test -f docs/adr/0042-bounded-sequential-shell-execution.md
	@test -f docs/adr/0043-bounded-multistage-pipelines.md
	@test -f docs/adr/0044-bounded-stdout-file-redirection.md
	@test -f docs/adr/0045-bounded-stdout-append-redirection.md
	@test -f docs/adr/0046-bounded-stdin-file-redirection.md
	@test -f docs/adr/0052-build-time-timer-rate-and-diagnostic-build.md
	@test -f docs/adr/0053-kernel-exclusion-domain.md
	@test -f docs/adr/0054-in-guest-latency-measurement.md
	@test -f docs/adr/0055-safe-return-reschedule.md
	@test -f docs/adr/0056-sse-state-in-task-context.md
	@test -f docs/adr/0057-launch-path-and-latency-baseline.md
	@test -f docs/adr/0058-normal-and-validation-builds.md
	@test -f docs/adr/0059-structured-system-log.md
	@test -f docs/userspace/logging.md
	@test -f docs/adr/0068-timed-sleep.md
	@test -f docs/adr/0067-stopping-jobs.md
	@test -f docs/adr/0064-asynchronous-exec-and-background-jobs.md
	@test -f docs/adr/0065-kernel-heap-discipline.md
	@test -f docs/adr/0066-fat32-long-names.md
	@test -f docs/adr/0062-startup-data-through-shared-memory.md
	@test -f docs/adr/0063-mapping-shared-memory.md
	@test -f docs/adr/0061-release-shell-commands-and-system-reset.md
	@test -f docs/adr/0060-fat32-subdirectories.md
	@test -f docs/development/building.md
	@test -f docs/security/threat-model.md
	@test -f docs/security/capabilities.md
	@test -f docs/security/memory-safety.md
	@test -f docs/security/attack-surface.md
	@test -f docs/security/boot-chain.md
	@test -f docs/architecture/boot.md
	@test -f docs/architecture/filesystem.md
	@test -f docs/architecture/linux-compat.md
	@test -f docs/architecture/networking.md
	@test -f docs/development/debugging.md
	@test -f docs/development/coding-style.md
	@test -f docs/development/adding-service.md
	@tests/docs/check.sh

# Rebuilds the committed static Linux fixtures from their C sources with the
# clang, lld, and musl sources TinyGo ships (userspace/linux/README.md). The
# ordinary build embeds the committed binaries and never runs this.
linux-fixtures:
	@userspace/linux/build.sh

# Linux ABI tests (docs/architecture/linux-x86_64-abi.md). The first two
# run on the host: the ELF parser against hostile and real images, and the
# pure translation code with the VFS protocol it speaks.
test-linux-elf:
	$(BUILD_ENV) go test ./kernel/compat/linux/elf ./userspace/linux ./tools/initramfs

test-linux-abi:
	$(BUILD_ENV) go test ./kernel/compat/linux ./kernel/compat/linux/abi ./kernel/vfs ./userspace/vfs

# One validation boot runs the release proofs, the hardening modes, two Linux
# processes at once, and Ctrl-C on a blocked Linux process. The musl, VFS, and
# security gates are parts of that one run, so their targets are the same.
test-linux-boot:
	@$(MAKE) --no-print-directory iso VALIDATION=1
	@$(MAKE) --no-print-directory test-disk VALIDATION=1 TEST_DISK=$(BUILD_DIR)/linux-virtio-blk.img
	@MEMORY=$(MEMORY) tests/boot/linux.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/linux-virtio-blk.img

test-linux-musl test-linux-vfs test-linux-security: test-linux-boot

# Static PIE load randomization (ADR 0219) on the default CPU, which has no
# RDRAND: repeated launches, fork, an exec chain, and brk, with the in-tree
# pie-probe only.
test-linux-aslr: iso
	@$(MAKE) --no-print-directory test-disk TEST_DISK=$(BUILD_DIR)/linux-aslr.img
	@MEMORY=$(MEMORY) tests/boot/linux-aslr.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/linux-aslr.img

# The process-composition proofs run in the same validation boot: fork, exec,
# pipes, wait, signals, poll, and the hardening and budget modes.
test-linux-process test-linux-exec test-linux-fork test-linux-pipe test-linux-signals test-linux-poll: test-linux-boot

test-linux-all: test-linux-elf test-linux-abi test-linux-boot

# Interoperability with a static x86_64 BusyBox the caller supplies. The
# repository carries no BusyBox, so this is no part of test-all.
#   make test-linux-busybox BUSYBOX=/path/to/busybox
# LINUX_EXTRA places further Linux programs under /system/linux of the
# installed system; several paths are separated as in PATH.
LINUX_EXTRA ?=
# Copy this host directory's contents, including subdirectories, into /apps
# on a newly installed disk. Existing DISK images are never updated by run.
LINUX_APPS_DIR ?=
# test-linux-shell is the same run: BusyBox sh starts programs, pipelines,
# redirections, and a script.
test-linux-shell: test-linux-busybox
test-linux-busybox:
	@test -n "$(BUSYBOX)" && test -f "$(BUSYBOX)" || { echo "BUSYBOX=/path/to/static/busybox is required" >&2; exit 2; }
	@$(MAKE) --no-print-directory iso VALIDATION=1
	@$(MAKE) --no-print-directory test-disk VALIDATION=1 LINUX_EXTRA=$(abspath $(BUSYBOX)) TEST_DISK=$(BUILD_DIR)/linux-busybox-virtio-blk.img
	@MEMORY=$(MEMORY) tests/boot/linux_busybox.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/linux-busybox-virtio-blk.img $(notdir $(BUSYBOX))

# Linux terminals (ADR 0206). test-linux-tty drives the repository's
# tty-probe on its terminal through the serial console: descriptor identity,
# /dev/tty, termios, sessions and groups, stop and continue, fsync, and
# canonical and raw keyboard input. It needs nothing outside the repository.
test-linux-tty:
	@$(MAKE) --no-print-directory iso VALIDATION=1
	@$(MAKE) --no-print-directory test-disk VALIDATION=1 TEST_DISK=$(BUILD_DIR)/linux-tty-virtio-blk.img
	@MEMORY=$(MEMORY) tests/boot/linux_tty.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/linux-tty-virtio-blk.img

# The same run with a static BusyBox and a static GNU nano the caller
# supplies: an interactive sh with job control and Ctrl-C, nano editing and
# saving a file from that shell and from the native one. No part of
# test-all: the repository carries neither program.
#   make test-linux-nano BUSYBOX=/path/to/busybox NANO=/path/to/nano [NCDU=/path/to/ncdu]
test-linux-interactive: test-linux-nano
test-linux-nano:
	@test -n "$(BUSYBOX)" && test -f "$(BUSYBOX)" || { echo "BUSYBOX=/path/to/static/busybox is required" >&2; exit 2; }
	@test -n "$(NANO)" && test -f "$(NANO)" || { echo "NANO=/path/to/static/nano is required" >&2; exit 2; }
	@tools/linuxfixture/check-static.sh "$(NANO)" "$(BUSYBOX)" $(if $(NCDU),"$(NCDU)")
	@$(MAKE) --no-print-directory iso VALIDATION=1
	@$(MAKE) --no-print-directory test-disk VALIDATION=1 LINUX_EXTRA=$(abspath $(BUSYBOX)):$(abspath $(NANO))$(if $(NCDU),:$(abspath $(NCDU))) TEST_DISK=$(BUILD_DIR)/linux-nano-virtio-blk.img
	@MEMORY=$(MEMORY) tests/boot/linux_tty.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/linux-nano-virtio-blk.img $(notdir $(BUSYBOX)) $(notdir $(NANO)) $(notdir $(NCDU))

# A static 7-Zip the caller supplies archives, tests, and extracts
# /system/linux on a diagnostic guest with SMP processors (four by default),
# and every extracted file must hash as its source. The run writes
# build/reports/linux-7zip.md. No part of test-all: the repository carries
# no 7-Zip.
#   make test-linux-7zip LINUX_EXTRA=/path/to/7zzs SMP=4
test-linux-7zip:
	@test -n "$(LINUX_EXTRA)" && test -f "$(LINUX_EXTRA)" || { echo "LINUX_EXTRA=/path/to/7zzs is required" >&2; exit 2; }
	@$(MAKE) --no-print-directory iso DIAG=1
	@$(MAKE) --no-print-directory test-disk DIAG=1 LINUX_EXTRA=$(abspath $(LINUX_EXTRA)) TEST_DISK=$(BUILD_DIR)/linux-7zip-virtio-blk.img
	@MEMORY=1G SMP=$(or $(SMP),4) tests/boot/linux_7zip.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/linux-7zip-virtio-blk.img $(abspath $(LINUX_EXTRA))

# Profiles the kernel's locks (ADR 0187): a diagnostic guest with SMP
# processors, four by default, runs the probe's smp, kernel, and domains
# workloads, native file copies, and with LINUX_EXTRA naming a 7zzs a 7-Zip
# archive, and build/reports/lock-profile.md gives each workload's
# acquisitions and contention per lock level.
#   make profile-locks [LINUX_EXTRA=/path/to/7zzs] [SMP=4]
profile-locks:
	@$(MAKE) --no-print-directory iso DIAG=1
	@$(MAKE) --no-print-directory test-disk DIAG=1 $(if $(LINUX_EXTRA),LINUX_EXTRA=$(abspath $(LINUX_EXTRA))) TEST_DISK=$(BUILD_DIR)/lock-profile-virtio-blk.img
	@MEMORY=1G SMP=$(or $(SMP),4) tests/boot/lock_profile.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/lock-profile-virtio-blk.img $(if $(LINUX_EXTRA),$(notdir $(LINUX_EXTRA)))

# Times four Linux calls beside their native counterparts in one guest and
# writes build/reports/linux-abi-<variant>.md. The numbers depend on the host.
test-linux-bench: iso
	@$(MAKE) --no-print-directory test-disk TEST_DISK=$(BUILD_DIR)/linux-bench-virtio-blk.img
	@MEMORY=$(MEMORY) tests/boot/linux_bench.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/linux-bench-virtio-blk.img

# Runs the committed Linux fixtures on a Linux kernel in an amd64 container
# and requires the exit status GoOS must reproduce. It needs Docker, so it is
# a reference check and no part of test-all.
test-linux-reference:
	@userspace/linux/run-on-linux.sh | tee /dev/stderr | grep -q '^exit=0$$'

# Runs the conformance probe on a real Linux kernel booted in QEMU, where no
# user-mode emulator stands between the program and the kernel and every
# result must be the exact Linux one. The caller supplies the kernel and a
# static BusyBox for the guest's /init; the repository carries neither.
#   make test-linux-kernel-reference KERNEL=/path/to/vmlinuz BUSYBOX=/path/to/busybox
test-linux-process-reference: test-linux-kernel-reference
test-linux-kernel-reference:
	@test -n "$(KERNEL)" && test -f "$(KERNEL)" || { echo "KERNEL=/path/to/linux/kernel/image is required" >&2; exit 2; }
	@test -n "$(BUSYBOX)" && test -f "$(BUSYBOX)" || { echo "BUSYBOX=/path/to/static/busybox is required" >&2; exit 2; }
	@userspace/linux/run-on-linux-kernel.sh $(KERNEL) $(BUSYBOX)

# Proxmox hardware lab (docs/development/proxmox-lab.md). tools/pvelab boots
# the same ISO and a fresh installed disk on a remote Proxmox VE host under
# KVM. None of these targets is part of test-all or release-check: they need
# the private host and the credentials in .env.
PVE_INPUT := $(BUILD_DIR)/pve/input
PVE_ISO := $(PVE_INPUT)/goos.iso
PVE_DISK := $(PVE_INPUT)/goos-disk.img
PVELAB = $(BUILD_ENV) go run ./tools/pvelab
PVE_RUN_FLAGS = --iso $(PVE_ISO) --disk $(PVE_DISK) $(PVE_FLAGS)

pve-doctor:
	@$(PVELAB) doctor

# The lab inputs: this configuration's ISO and a new installed disk, made
# afresh on every call so no run sees what an earlier one wrote. DISK is never
# touched.
pve-artifacts: iso
	@mkdir -p $(PVE_INPUT)
	@$(MAKE) --no-print-directory test-disk TEST_DISK=$(PVE_DISK)
	@cp $(ISO) $(PVE_ISO)
	@printf 'lab inputs %s and %s\n' '$(PVE_ISO)' '$(PVE_DISK)'

test-pve-smoke: pve-artifacts
	@$(PVELAB) run --scenario smoke $(PVE_RUN_FLAGS)

test-pve-lscpu: pve-artifacts
	@$(PVELAB) run --scenario lscpu --cpu host --sockets 2 --cores 2 $(PVE_RUN_FLAGS)

test-pve-smp: pve-artifacts
	@$(PVELAB) run --scenario lscpu --cpu host --sockets 2 --cores 2 $(PVE_RUN_FLAGS)
	@$(PVELAB) run --scenario smp --cpu host --sockets 1 --cores 4 $(PVE_RUN_FLAGS)

# Native threads under KVM on eight processors (ADR 0203): the thread checks,
# the allocator workloads of ADR 0205, then the allocator timed with the heap
# lock alone and with thread caches, into thread-allocator.md in the run's
# directory. threadprobe is in validation images only.
test-pve-threads:
	@$(MAKE) --no-print-directory pve-artifacts VALIDATION=1
	@$(PVELAB) run --scenario threads --cpu host --sockets 1 --cores 8 $(PVE_RUN_FLAGS)

test-pve-linux: pve-artifacts
	@$(PVELAB) run --scenario linux $(PVE_RUN_FLAGS)

# DHCP on the lab bridge (PVE_NET_BRIDGE) through the GoOS driver and network
# service, then a ping of the gateway the DHCP server named.
test-pve-network: pve-artifacts
	@$(PVELAB) run --scenario network $(PVE_RUN_FLAGS)

# Linux IPv4 sockets under KVM on four host cores (ADR 0210): the netprobe
# loopback groups and benchmarks with net0 on the lab bridge, BusyBox httpd,
# wget and curl over loopback, and a linuxsockd fault. The validation image
# carries the fault command.
#   make test-pve-linux-network BUSYBOX=/path/to/busybox CURL=/path/to/curl
test-pve-linux-network:
	@test -n "$(BUSYBOX)" && test -f "$(BUSYBOX)" || { echo "BUSYBOX=/path/to/static/busybox is required" >&2; exit 2; }
	@test -n "$(CURL)" && test -f "$(CURL)" || { echo "CURL=/path/to/static/curl is required" >&2; exit 2; }
	@tools/linuxfixture/check-static.sh "$(BUSYBOX)" "$(CURL)"
	@$(MAKE) --no-print-directory pve-artifacts VALIDATION=1 LINUX_EXTRA=$(abspath $(BUSYBOX)):$(abspath $(CURL))
	@$(PVELAB) run --scenario linux-network --cpu host --sockets 1 --cores 4 $(PVE_RUN_FLAGS)

# A diagnostic run of a static 7-Zip the caller supplies on four host cores.
# DIAG=1 gives the guest the diag command, whose DIAG linux line names the
# refused calls and whose DIAG sched line the parallel peaks.
#   make test-pve-7zip LINUX_EXTRA=/path/to/7zzs
test-pve-7zip:
	@test -n "$(LINUX_EXTRA)" && test -f "$(LINUX_EXTRA)" || { echo "LINUX_EXTRA=/path/to/7zzs is required" >&2; exit 2; }
	@$(MAKE) --no-print-directory pve-artifacts DIAG=1 LINUX_EXTRA=$(abspath $(LINUX_EXTRA))
	@$(PVELAB) run --scenario 7zip --cpu host --sockets 1 --cores 4 $(PVE_RUN_FLAGS)

# Linux terminals under KVM: tty-probe, an interactive BusyBox sh, and GNU
# nano over the guest's serial console (ADR 0206).
#   make test-pve-nano BUSYBOX=/path/to/busybox NANO=/path/to/nano
test-pve-nano:
	@test -n "$(BUSYBOX)" && test -f "$(BUSYBOX)" || { echo "BUSYBOX=/path/to/static/busybox is required" >&2; exit 2; }
	@test -n "$(NANO)" && test -f "$(NANO)" || { echo "NANO=/path/to/static/nano is required" >&2; exit 2; }
	@tools/linuxfixture/check-static.sh "$(NANO)" "$(BUSYBOX)"
	@$(MAKE) --no-print-directory pve-artifacts DIAG=1 LINUX_EXTRA=$(abspath $(BUSYBOX)):$(abspath $(NANO))
	@$(PVELAB) run --scenario nano --cpu host --sockets 1 --cores 4 $(PVE_RUN_FLAGS)

# ext4 under KVM on four host cores (ADR 0227): fsbench, five rounds, on a
# 1 GiB ext4 partition mounted read-write beside the installed system. The
# Linux reference runs the same fsbench on a volume from the same script.
test-pve-ext4: iso system-tree
	@mkdir -p $(PVE_INPUT)
	@rm -f $(PVE_DISK) $(PVE_INPUT)/system.img $(PVE_INPUT)/bench.img
	@$(BUILD_ENV) go run ./tools/mkfat32 -new -size auto -tree $(SYSTEM_TREE) $(PVE_INPUT)/system.img >/dev/null
	@tools/ext4fixture/make-bench-volume.sh $(PVE_INPUT)/bench.img
	@$(BUILD_ENV) go run ./tools/diskcompose -part goos-system:data:$(PVE_INPUT)/system.img \
		-part goos-bench:linux:$(PVE_INPUT)/bench.img $(PVE_DISK)
	@rm -f $(PVE_INPUT)/system.img $(PVE_INPUT)/bench.img
	@cp $(ISO) $(PVE_ISO)
	@$(PVELAB) run --scenario ext4-bench --cpu host --sockets 1 --cores 4 $(PVE_RUN_FLAGS)

# The network benchmark under KVM on four host cores, in one VM: two warm-up
# and nine measured rounds of netprobe bench (Linux sockets over loopback),
# netbench (native GTCP and GUDP over loopback) and netprobe remote against
# benchpeer.py on the node. The image is a release build: OPT=2, DIAG=0,
# VALIDATION=0. The report goes to build/reports/linux-network-perf-hzN-optM
# .json and .md and sets the Linux medians against the targets.
# BENCH_GATE=1 fails when the hard envelope is not met. BENCH_DIAG=1 adds a
# DIAG=1 build that reports how each DIAG counter changes per 64 KiB written
# and per request-reply round. The -hz target repeats the benchmark at HZ=100,
# 250 and 1000 and compares the medians in linux-network-perf-hz.md; with
# BENCH_DIAG=1 it adds the counter pass once, at HZ (default 100).
BENCH_OPT ?= 2
BENCH_GATE ?= 0
BENCH_DIAG ?= 0
BENCH_RUNS ?= 9
BENCH_WARMUPS ?= 2
BENCH_STREAM_MIB ?= 32
BENCH_DIAG_ROUNDS ?= 2000
BENCH_HZ_VALUES := 100 250 1000
BENCH_REPORTS := $(abspath $(BUILD_DIR)/reports)
BENCH_PVE_FLAGS = --cpu host --sockets 1 --cores 4 --bench-hz $(HZ) --bench-opt $(BENCH_OPT) \
	--bench-runs $(BENCH_RUNS) --bench-warmups $(BENCH_WARMUPS) --bench-stream-mib $(BENCH_STREAM_MIB) \
	--bench-diag-rounds $(BENCH_DIAG_ROUNDS) --bench-reports $(BENCH_REPORTS) $(if $(filter 1,$(BENCH_GATE)),--bench-gate)

bench-pve-linux-network:
	@$(MAKE) --no-print-directory pve-artifacts OPT=$(BENCH_OPT) DIAG=0 VALIDATION=0
	@$(PVELAB) run --scenario linux-network-bench $(BENCH_PVE_FLAGS) --bench-diag 0 $(PVE_RUN_FLAGS)
ifeq ($(BENCH_DIAG),1)
	@$(MAKE) --no-print-directory bench-pve-linux-network-diag
endif

# The counter pass alone: one DIAG=1 run of each workload, for the report's
# counter deltas.
bench-pve-linux-network-diag:
	@$(MAKE) --no-print-directory pve-artifacts OPT=$(BENCH_OPT) DIAG=1 VALIDATION=0
	@$(PVELAB) run --scenario linux-network-diag $(BENCH_PVE_FLAGS) --bench-diag 1 $(PVE_RUN_FLAGS)

# The Linux stream stress: netprobe's loopback stream again and again, each
# transfer under a watchdog, then on KVM one 4 GiB transfer. A transfer that
# stops leaves a snapshot of the rings, linuxsockd's sockets and netd's
# endpoints. STRESS_MODE picks release KVM, DIAG KVM or DIAG TCG (QEMU
# here, which needs BUSYBOX and CURL like test-linux-network).
#   make stress-linux-stream STRESS_MODE=kvm|kvm-diag|tcg STRESS_COUNT=1000
STRESS_MODE ?= kvm
STRESS_COUNT ?= 1000
STRESS_LONG_MIB ?= 4096
stress-linux-stream:
ifeq ($(STRESS_MODE),tcg)
	@$(MAKE) --no-print-directory test-linux-network DIAG=1 LINUX_NETWORK_SCENARIOS=stress STRESS_COUNT=$(or $(filter-out 1000,$(STRESS_COUNT)),200)
else
	@$(MAKE) --no-print-directory pve-artifacts OPT=$(BENCH_OPT) DIAG=$(if $(filter kvm-diag,$(STRESS_MODE)),1,0) VALIDATION=0
	@$(PVELAB) run --scenario linux-stream-stress $(BENCH_PVE_FLAGS) --bench-diag $(if $(filter kvm-diag,$(STRESS_MODE)),1,0) \
		--stress-count $(STRESS_COUNT) --stress-long-mib $(STRESS_LONG_MIB) $(PVE_RUN_FLAGS)
endif

bench-pve-linux-network-hz:
	@for hz in $(BENCH_HZ_VALUES); do \
		diag=0; [ $$hz = $(HZ) ] && diag=$(BENCH_DIAG); \
		$(MAKE) --no-print-directory bench-pve-linux-network HZ=$$hz BENCH_DIAG=$$diag || exit $$?; \
	done
	@$(PVELAB) bench-compare --out $(BENCH_REPORTS)/linux-network-perf-hz.md \
		$(foreach hz,$(BENCH_HZ_VALUES),$(BENCH_REPORTS)/linux-network-perf-hz$(hz)-opt$(BENCH_OPT).json)

# Boots the smoke scenario and keeps the VM for debugging; pvelab prints the
# run ID that pvelab destroy --run takes.
pve-run: pve-artifacts
	@$(PVELAB) run --scenario smoke --keep $(PVE_RUN_FLAGS)

test-pvelab:
	$(BUILD_ENV) go test ./tools/pvelab

test-hardware: test-pve-smoke test-pve-lscpu test-pve-linux test-pve-network

# Waits for every reader and writer of a generated toolchain root, then
# removes the whole build directory (tools/rootlock).
clean:
	@GOTOOLCHAIN=local go run ./tools/rootlock clean $(BUILD_DIR)

distclean: clean

toolchain-check:
	@OVMF_CODE='$(OVMF_CODE)' tools/toolchain-check.sh

version:
	@printf '%s\n' '$(VERSION)'

help:
	@printf '%s\n' \
	  'GoOS build targets:' \
	  '  all/iso          build the bootable x86_64 ISO' \
	  '  kernel          build the UEFI kernel' \
	  '  kernel-iso      rebuild the kernel and boot ISO' \
	  '  boot-service-vfs rebuild VFS and the boot ISO' \
	  '  service-NAME    build one service, e.g. service-netd' \
	  '  command-NAME    build one command, e.g. command-netbench4' \
	  '  dev-service-NAME  install one service on an existing development disk' \
	  '  dev-command-NAME  install one command on an existing development disk' \
	  '  disk-update     copy the system tree onto DISK without removing stale files' \
	  '  DISK_ASSOCIATE=1  explicitly associate DISK with the current build variant' \
	  '  run             boot with QEMU and serial on this terminal, from DISK' \
	  '  RECOVERY=1      run, run-gui: boot into recovery mode' \
	  '  system-image    build the ISO and an installed system volume image' \
	  '  disk            install the system on a new DISK (default build/goos-disk.img); refuses an existing one' \
	  '  disk-overwrite  install the system on DISK, replacing what is there' \
	  '  disk size       automatic from system tree, minimum 512 MiB plus 5% free data clusters' \
	  '  LINUX_APPS_DIR=dir  copy the directory contents into /apps on a new disk' \
	  '  LINUX_EXTRA=file   copy Linux executable file(s) into /system/linux' \
	  '  test-system-boot boot an installed disk and the recovery cases in QEMU' \
	  '  run-gui         boot with QEMU graphical display and serial on this terminal' \
	  '  QEMU_DISPLAY=x  GUI backend for run-gui (default cocoa; gtk/sdl on other hosts)' \
	  '  run-debug       boot paused with GDB server on tcp/1234' \
	  '  test-console-gui validate framebuffer pixels and PS/2 input headlessly' \
	  '  HZ=100|250|1000 timer rate for any build target (default 250)' \
	  '  DIAG=0|1        normal build (default) or diagnostic build with diag dump' \
	  '  OPT=2|1|s|z     TinyGo optimisation level (default 2, fastest; z smallest)' \
	  '  MEMORY=512M     guest RAM for run and the QEMU tests, e.g. MEMORY=4G' \
	  '  SMP=1           guest vCPUs for run/run-gui/run-debug, as cores in one socket' \
	  '  version         print the release from internal/version/version.go' \
	  '  linux-fixtures  rebuild the static Linux test fixtures under userspace/linux' \
	  '  test-linux-reference run those fixtures on a Linux kernel in Docker' \
	  '  test-linux-kernel-reference KERNEL=path BUSYBOX=path  run the probe on a Linux kernel in QEMU' \
	  '  test-linux-all  Linux ABI host tests and the Linux end-to-end boot' \
	  '  test-linux-aslr static PIE ASLR: repeated launch/fork/exec on qemu64 without RDRAND' \
	  '  test-linux-busybox BUSYBOX=path  run BusyBox applets from a static busybox' \
	  '  test-linux-network BUSYBOX=path CURL=path  Linux sockets: netprobe, nc, wget, httpd, curl, service faults' \
	  '  test-linux-7zip LINUX_EXTRA=path  archive, extract, and hash with a static 7zzs on SMP=4' \
	  '  profile-locks [LINUX_EXTRA=path]  lock acquisitions and contention per workload on SMP=4' \
	  '  test-crypto-frames build real SHA-256/ECDSA probe ELFs and run the stack-frame checker' \
	  '  test-build-concurrency exercise generated-toolchain root locks across independent make processes' \
	  '  test-race       concurrency tests of handles, channels, Linux tables, waits, and the scheduler under the race detector' \
	  '  test-linux-bench time Linux calls beside native ones into build/reports' \
	  '  test            run host unit and artifact integration tests' \
	  '  release-check   run the release gate: reproducible build, all tests, docs, release checks' \
	  '  test-all        run the complete validation gate, including QEMU' \
	  '  test-security   run capability, handle, and VM security tests' \
	  '  test-tls        run the offline native HTTPS/TLS validation gate' \
	  '  test-remote     run native SSH/SFTP validation across two boots' \
	  '  test-trust-update run the signed trust-bundle update validation gate' \
	  '  test-lscpu      validate CPU topology reporting in QEMU' \
	  '  test-boot       boot QEMU headlessly and check serial markers' \
	  '  test-vfs-serial run test-boot with the serial VFS fallback (VFS_RUNTIME=serial)' \
	  '  test-goroutines/test-goroutine-gc/test-goroutine-io/test-goroutine-panic  goroutine suites in QEMU' \
	  '  test-memory     check the reclaimable native heap on the host and in QEMU' \
	  '  test-smp        boot four processors and prove they run tasks at once' \
	  '  test-native-threads  native threads: parallel run, joins, quota, faults' \
	  '  test-thread-gc  the roots of every thread survive a stop-the-world collection' \
	  '  test-thread-allocator  thread caches, goal, idle, quota: host model, race, and guest checks' \
	  '  bench-thread-allocator  heap lock against thread caches on 1, 2, 4, 8 threads' \
	  '  test-stress     run parallel QEMU command stress (STRESS_RUNS, STRESS_ROUNDS)' \
	  '  test-storage-stress run the FAT32 model, failure, and fsck workload at scale' \
	  '  test-fat32         run the FAT32 format tests, host FAT tools included' \
	  '  test-ext4-unit     run the ext4 reader and mutation tests against pinned Linux images' \
	  '  test-ext4-mutations check mutated images with the pinned e2fsck and debugfs (Docker)' \
	  '  test-ext4-rw       boot read-write ext4 volumes, restart faults, check them with e2fsck (Docker)' \
	  '  test-ext4-sparse-super2-{unit,fixtures,mutations,vm,roundtrip} sparse_super2 writer gates (M8c)' \
	  '  test-fat32-stress  run them at scale: huge files and clusters, fuzzing' \
	  '  test-partitions    run the MBR/GPT partition and block-slice tests' \
	  '  test-latency    measure command latency in QEMU into build/reports (LATENCY_REPEATS)' \
	  '  test-microbench measure context switch, IPC, and VFS reads in QEMU (MICROBENCH_REPEATS)' \
	  '  test-performance run host and in-guest microbenchmarks into build/reports' \
	  '  test-incremental check build isolation in a temporary source tree' \
	  '  test-reproducible build the ISO twice from clean and compare every artifact' \
	  '  lint/fmt/docs   quality checks' \
	  '  clean           remove build artifacts' \
	  '  toolchain-check validate tools and pinned versions (tools/toolchain.versions)' \
	  '  pve-doctor      check the Proxmox lab settings in .env (docs/development/proxmox-lab.md)' \
	  '  test-pve-smoke  boot a fresh disk on Proxmox under KVM' \
	  '  test-pve-lscpu validate 2-socket, 4-vCPU topology; test-pve-smp is an alias' \
	  '  test-pve-threads run native thread checks and the thread allocator benchmark on Proxmox' \
	  '  test-pve-linux  run the static Linux programs on Proxmox' \
	  '  test-pve-7zip LINUX_EXTRA=path  run a static 7zzs on Proxmox and report refused calls' \
	  '  pve-run         boot on Proxmox and keep the VM for debugging' \
	  '  bench-pve-linux-network [BENCH_GATE=1] [BENCH_DIAG=1]  Linux, native and host-guest network benchmark on Proxmox' \
	  '  bench-pve-linux-network-hz  the network benchmark at HZ=100, 250 and 1000, compared'

# Explicit maintenance only: local input and optional external signing key.
TRUST_SOURCE ?= security/ca-source.pem
TRUST_OUTPUT ?= security/ca-certificates.pem
TRUST_SEQUENCE ?=
TRUST_SOURCE_DATE ?=
TRUST_SOURCE_URL ?=
TRUST_SIGNING_KEY ?=
TRUST_OLD_BUNDLE ?=
.PHONY: trust-update
trust-update:
	@test -n '$(TRUST_SEQUENCE)' -a -n '$(TRUST_SOURCE_DATE)' || { echo 'trust-update requires TRUST_SEQUENCE and TRUST_SOURCE_DATE' >&2; exit 2; }
	$(BUILD_ENV) go run ./tools/truststore -sequence '$(TRUST_SEQUENCE)' -source-date '$(TRUST_SOURCE_DATE)' $(if $(strip $(TRUST_SOURCE_URL)),-source-url '$(TRUST_SOURCE_URL)') $(if $(strip $(TRUST_OLD_BUNDLE)),-old '$(TRUST_OLD_BUNDLE)') $(if $(strip $(TRUST_SIGNING_KEY)),-sign-key '$(TRUST_SIGNING_KEY)') '$(TRUST_SOURCE)' '$(TRUST_OUTPUT)'

.PHONY: test-trust-update
test-trust-update:
	@$(MAKE) --no-print-directory iso system-tree VALIDATION=1 VALIDATION_CA_BUNDLE=tools/tlsfixture/testdata/root-cert.pem VALIDATION_TRUST_UPDATE_URL=https://tls.test/update
	@MEMORY=$(MEMORY) SMP=$(or $(SMP),1) sh tests/boot/trust-update.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/variants/hz$(HZ)$(if $(filter 1,$(DIAG)),-diag)-validation-opt$(OPT)/system

.PHONY: test-goroutine-compiler test-vfs-goroutine-acceptance
# Compile the real fixture and inspect its linked transport and LLVM lowering.
test-goroutine-compiler: $(GOROUTINE_ROOT_STAMP) $(INIT_RUNTIME)
	$(BUILD_ENV) go test ./tools/goroutineroot ./tools/stackframes
	@mkdir -p $(OUT_DIR)/goroutine-compiler
	$(GOROUTINE_BUILD) -o $(OUT_DIR)/goroutine-compiler/fixture.elf ./userspace/bin/goprobe
	$(GOROUTINE_BUILD) -o $(OUT_DIR)/goroutine-compiler/fixture.ll ./userspace/bin/goprobe
	@$(STACKFRAMES) $(OUT_DIR)/goroutine-compiler/fixture.elf
	sh tests/boot/goroutine_compiler.sh $(OUT_DIR)/goroutine-compiler/fixture.elf $(OUT_DIR)/goroutine-compiler/fixture.ll $(OUT_DIR)/goroutine-compiler/evidence

GOROUTINE_SMP ?= 4
.PHONY: goroutine-test-images test-goroutines test-goroutine-gc test-goroutine-io test-goroutine-panic bench-goroutines test-pve-goroutines
goroutine-test-images:
	@$(MAKE) --no-print-directory command-index VALIDATION=1
	@$(MAKE) --no-print-directory -j8 iso VALIDATION=1
	@$(MAKE) --no-print-directory -j8 test-disk VALIDATION=1 TEST_DISK=$(BUILD_DIR)/goroutines-test.img

test-goroutines: goroutine-test-images
	@SUITE=runtime SMP=$(GOROUTINE_SMP) MEMORY=$(MEMORY) tests/boot/goroutines.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/goroutines-test.img

# The goprobe ELF of the validation images, which goroutine-test-images
# builds, for the instruction-hold check.
GOROUTINE_PROBE_ELF = $(BUILD_DIR)/variants/hz$(HZ)$(if $(filter 1,$(DIAG)),-diag)-validation$(if $(filter 1,$(VFS_PROBE)),-vfsprobe)$(if $(filter 1,$(EXT4_RESTART_GATE)),-ext4-restart)$(if $(filter-out $(VFS_RUNTIME_DEFAULT),$(VFS_RUNTIME)),-vfs$(VFS_RUNTIME))-opt$(OPT)/userspace/bin-elf/goprobe.elf
test-goroutine-gc: goroutine-test-images
	@GOPROBE_ELF=$(GOROUTINE_PROBE_ELF) SUITE=gc SMP=$(GOROUTINE_SMP) MEMORY=$(MEMORY) tests/boot/goroutines.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/goroutines-test.img

test-goroutine-io: goroutine-test-images
	@SUITE=io SMP=$(GOROUTINE_SMP) MEMORY=$(MEMORY) tests/boot/goroutines.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/goroutines-test.img

test-goroutine-panic: goroutine-test-images
	@SUITE=panic SMP=$(GOROUTINE_SMP) MEMORY=$(MEMORY) tests/boot/goroutines.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/goroutines-test.img

# This named, explicit variant is the end-to-end acceptance fixture for the
# real two-worker goroutine VFS. It is intentionally not part of ordinary
# validation boots or test-all: the fixture also gathers a memory plateau.
test-vfs-goroutine-acceptance: VFS_PROBE=1
test-vfs-goroutine-acceptance: VALIDATION=1
test-vfs-goroutine-acceptance:
	@$(MAKE) --no-print-directory command-index VALIDATION=1 VFS_PROBE=1
	@$(MAKE) --no-print-directory -j8 iso VALIDATION=1 VFS_PROBE=1
	@$(MAKE) --no-print-directory -j8 test-disk VALIDATION=1 VFS_PROBE=1 TEST_DISK=$(BUILD_DIR)/vfs-goroutine-acceptance.img
	@VFSPROBE=1 SUITE=runtime SMP=$(GOROUTINE_SMP) MEMORY=$(MEMORY) tests/boot/goroutines.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/vfs-goroutine-acceptance.img

bench-goroutines: goroutine-test-images
	@SUITE=bench SMP=$(GOROUTINE_SMP) MEMORY=$(MEMORY) tests/boot/goroutines.sh $(ISO) $(OVMF_CODE) $(BUILD_DIR)/goroutines-test.img

test-pve-goroutines:
	@$(MAKE) --no-print-directory -j8 pve-artifacts VALIDATION=1
	@$(PVELAB) run --scenario goroutines --cpu host --sockets 1 --cores 8 $(PVE_RUN_FLAGS)

.PHONY: test-pve-native-concurrency
# Runtime, region rendezvous and fenced VFS recovery in one validation guest.
test-pve-native-concurrency:
	@$(MAKE) --no-print-directory -j8 pve-artifacts VALIDATION=1 VFS_PROBE=1
	@$(PVELAB) run --scenario native-concurrency --cpu host --sockets 1 --cores 8 $(PVE_RUN_FLAGS)

# Native concurrency contracts (docs/development/native-concurrency-audit.md).
# test-concurrency-audit checks that every package-level variable under
# userspace/ has an audit row; test-userspace-libs runs the libraries'
# concurrency tests with the race detector.
USERSPACE_LIB_PACKAGES := ./userspace/runtime/lock ./userspace/runtime/pages ./userspace/utility ./userspace/pathpage ./userspace/log ./userspace/startup ./userspace/fsproto ./userspace/terminal
.PHONY: test-concurrency-audit test-userspace-libs
test-concurrency-audit:
	$(BUILD_ENV) go test -count=1 ./tools/concurrencyaudit
	$(BUILD_ENV) go run ./tools/concurrencyaudit

test-userspace-libs:
	$(BUILD_ENV) go test -race -count=1 $(USERSPACE_LIB_PACKAGES)

# Resource policy (docs/architecture/resource-policy.md, ADR 0215): every
# Max* bound under kernel/ and userspace/ needs an inventory row. test-unit
# runs the same check through go test ./...
.PHONY: test-resource-policy
test-resource-policy:
	$(BUILD_ENV) go test -count=1 ./tools/resourcepolicy
	$(BUILD_ENV) go run ./tools/resourcepolicy
