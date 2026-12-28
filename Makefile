# s3duck-tui Makefile
#
# Cross-build targets + Debian packaging.
#
# Supported build types (see docs/DESIGN.md: "Linux, FreeBSD and macOS / Windows
# builds, statically linkable"):
#
#   x86_64            linux/amd64            (default toolchain, may link libc)
#   x86_64-static     linux/amd64            (CGO disabled -> fully static)
#   freebsd-x86_64    freebsd/amd64          (static)
#   uconsole          linux/arm64            (ClockworkPi uConsole, CM4)
#   pizero2w          linux/arm64            (Raspberry Pi Zero 2 W, 64-bit OS)
#   pizero2w-armhf    linux/arm  GOARM=7     (Pi Zero 2 W, 32-bit Raspberry Pi OS)
#   licheerv          linux/riscv64          (LicheeRV Nano (W), riscv64)
#   darwin            darwin/amd64 + arm64   (bonus, README-documented)
#   windows           windows/amd64          (bonus, README-documented)
#
# Debian packages (.deb via dpkg-deb; same DEBIAN/ template and package layout
# as build-deb.sh, but every binary here is built CGO-off with -trimpath -s -w,
# where build-deb.sh links a native-arch build statically through cgo):
#   deb-amd64  deb-arm64  deb-armhf  deb-riscv64   ->  build/<pkg>.deb
#
# RPM packages (binary-only rpmbuild; spec in packaging/rpm/):
#   rpm-x86_64  rpm-aarch64  rpm-armv7hl  rpm-riscv64  ->  build/<pkg>.rpm
#
# FreeBSD pkg(8) package (packaging/freebsd/mkpkg.sh, no FreeBSD host needed):
#   freebsd-pkg  ->  build/s3duck-tui-<ver>-freebsd-amd64.pkg
#
# Windows installer (NSIS; packaging/windows/s3duck-tui.nsi):
#   windows-installer  ->  build/s3duck-tui-<ver>-windows-amd64-setup.exe
#
# Every target runs inside the builder image (packaging/Dockerfile), with
# networking off and as the invoking user: digest-pinned Go, snapshot-pinned
# apt, modules and staticcheck baked in and checked against go.sum. The host
# needs only make and Docker, and the same tree gives the same artifacts on any
# of them. The rules themselves are in packaging/build.mk; this file only
# decides where they run. NATIVE=1 runs them on the host instead:
#
#   make NATIVE=1 test
#
# `make tidy` is the one target that uses the network, to resolve modules.
#
# The version is hard-coded in three places — VERSION here, versionText in
# internal/ui/widgets/view.go and version= in build-deb.sh — so a release bumps
# all three; TestVersionMatchesPackaging fails the build if one is missed.
# DEBIAN/control carries placeholders rather than values: both packaging paths
# substitute the version, the architecture and the installed size (measured
# from the staged tree, so it cannot drift the way a literal did).
# `make debs VERSION=x.y.z` relabels the package and file names ONLY: the
# binary inside still reports the compiled-in versionText.

APP        := s3duck-tui
PKG        := ./cmd/s3duck-tui
GO         ?= go
VERSION    ?= 0.18.0
# Stamped into the binary for --version. The commit is passed into the
# container, which never consults git.
COMMIT     ?= $(shell git rev-parse --short=12 HEAD 2>/dev/null)$(shell git diff --quiet HEAD 2>/dev/null || echo -dirty)
# Reproducible timestamps, in the binary and in packages: the last commit's
# time, unless given.
SOURCE_DATE_EPOCH ?= $(shell git log -1 --format=%ct 2>/dev/null || echo 0)
export SOURCE_DATE_EPOCH

BUILD_DIR  := build
DIST_DIR   := dist

.DEFAULT_GOAL := help

.PHONY: help
help:
	@echo "s3duck-tui build targets (VERSION=$(VERSION)):"
	@echo "Every target runs in the pinned builder image, offline; NATIVE=1 uses this host."
	@echo "  make all | release      - EVERYTHING (binaries, debs, rpms, freebsd pkg,"
	@echo "                             windows installer) plus SHA256SUMS"
	@echo "  make build | binaries   - all binary build types into $(DIST_DIR)/"
	@echo "  make x86_64             - linux/amd64 (default toolchain)"
	@echo "  make x86_64-static      - linux/amd64 fully static (CGO off)"
	@echo "  make freebsd-x86_64     - freebsd/amd64 static"
	@echo "  make uconsole           - linux/arm64 (ClockworkPi uConsole CM4)"
	@echo "  make pizero2w           - linux/arm64 (Pi Zero 2 W, 64-bit OS)"
	@echo "  make pizero2w-armhf     - linux/arm v7 (Pi Zero 2 W, 32-bit OS)"
	@echo "  make licheerv           - linux/riscv64 (LicheeRV Nano (W))"
	@echo "  make darwin windows     - macOS / Windows (README-documented)"
	@echo "  make debs               - deb-amd64 + deb-arm64 + deb-armhf + deb-riscv64"
	@echo "  make rpms               - rpm-x86_64 + rpm-aarch64 + rpm-armv7hl + rpm-riscv64"
	@echo "  make freebsd-pkg        - FreeBSD pkg(8) package (amd64)"
	@echo "  make windows-installer  - NSIS setup.exe (amd64)"
	@echo "  make manifests          - Homebrew/AUR/Scoop files from SHA256SUMS"
	@echo "  make builder-image      - (re)build the hermetic builder image"
	@echo "  make test | test-race | check | staticcheck | vet | fmt | tidy | run | clean"
	@echo "  make test-integration   - tagged suite (-race) against a throwaway MinIO"
	@echo "  make e2e                - the real binary, in tmux, against MinIO, all in Docker"

.PHONY: clean
clean:
	rm -rf $(BUILD_DIR) $(DIST_DIR) $(APP) SHA256SUMS

DOCKER        ?= docker
BUILDER_IMAGE ?= s3duck-tui-builder
# Compiled packages, kept between runs so `make test` is not a cold build each
# time. Go keys the cache by content, so it can make a build faster but not
# different; the release build does not use it at all.
CACHE_VOLUME  ?= s3duck-tui-gocache

.PHONY: builder-image
builder-image:
	$(DOCKER) build -q -f packaging/Dockerfile -t $(BUILDER_IMAGE) . >/dev/null

# Both suites that need a server run in a compose project of their own: MinIO on
# a tmpfs and the builder image, on a private network, torn down afterwards.
.PHONY: test-integration
test-integration: builder-image
	@$(DOCKER) volume create $(CACHE_VOLUME) >/dev/null
	BUILDER_IMAGE=$(BUILDER_IMAGE) CACHE_VOLUME=$(CACHE_VOLUME) ./e2e/run.sh integration

# The end-to-end suite: the real binary, driven through tmux. Narrow it with
# E2E_RUN, a go test -run pattern; split it over E2E_SHARDS runners.
#   make e2e E2E_RUN=Undo
E2E_RUN    ?=
E2E_SHARDS ?= 4

.PHONY: e2e
e2e: builder-image
	@$(DOCKER) volume create $(CACHE_VOLUME) >/dev/null
	BUILDER_IMAGE=$(BUILDER_IMAGE) CACHE_VOLUME=$(CACHE_VOLUME) E2E_SHARDS=$(E2E_SHARDS) ./e2e/run.sh e2e $(if $(E2E_RUN),-run '$(E2E_RUN)')

# Inside the image the variable is set for us.
ifeq ($(S3DUCK_BUILDER),1)
NATIVE := 1
endif

ifeq ($(NATIVE),1)

include packaging/build.mk

.PHONY: run
run:
	$(GO) run $(PKG)

.PHONY: all build
all: release
build: binaries

else

in_builder = $(DOCKER) run --rm --hostname s3duck-builder \
	-u "$$(id -u):$$(id -g)" -v "$(CURDIR):/src" -w /src \
	-e SOURCE_DATE_EPOCH -e COMMIT=$(COMMIT) -e VERSION=$(VERSION)

# Targets that only build or check the tree.
CONTAINER_TARGETS := build binaries fmt vet test test-race check staticcheck \
	x86_64 x86_64-static x86_64_static freebsd-x86_64 uconsole pizero2w \
	pizero2w-armhf licheerv darwin windows \
	debs deb-amd64 deb-arm64 deb-armhf deb-riscv64 \
	rpms rpm-x86_64 rpm-aarch64 rpm-armv7hl rpm-riscv64 \
	freebsd-pkg windows-installer manifests

.PHONY: $(CONTAINER_TARGETS)
$(CONTAINER_TARGETS): builder-image
	$(in_builder) --network none -v $(CACHE_VOLUME):/cache -e GOCACHE=/cache/go-build \
		$(BUILDER_IMAGE) make $@

.PHONY: all release
all release: builder-image
	$(in_builder) --network none $(BUILDER_IMAGE) make -j4 --output-sync=target release
	@echo
	@echo "== artifacts =="
	@cat SHA256SUMS

# Resolving modules is what this target is for, so it alone gets a network.
.PHONY: tidy
tidy: builder-image
	$(in_builder) -e GOPROXY=https://proxy.golang.org -e GOFLAGS=-mod=mod \
		-e GOMODCACHE=/tmp/mod $(BUILDER_IMAGE) make tidy

# The binary that runs here is the static one the builder made.
.PHONY: run
run: x86_64-static
	./$(DIST_DIR)/$(APP)-$(VERSION)-linux-amd64-static

endif
