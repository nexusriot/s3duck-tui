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
# `make all` builds ALL of the above (binaries, debs, rpms, FreeBSD binary +
# pkg, Windows exe + installer) inside the hermetic builder image
# (packaging/Dockerfile: digest-pinned Go, snapshot-pinned apt, modules baked
# in), run with --network none as the invoking user. Host needs only Docker.
# `make release` is the same build without the container, for hosts (or the
# builder itself) that already have go, dpkg-deb, rpmbuild and makensis.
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
LDFLAGS    ?= -s -w
BUILD_DIR  := build
DIST_DIR   := dist

# go_build: $(1)=GOOS $(2)=GOARCH $(3)=output-name $(4)=CGO_ENABLED $(5)=GOARM(optional)
define go_build
	@mkdir -p $(DIST_DIR)
	CGO_ENABLED=$(4) GOOS=$(1) GOARCH=$(2) $(if $(5),GOARM=$(5),) \
		$(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST_DIR)/$(3) $(PKG)
	@echo ">> $(DIST_DIR)/$(3)"
endef

# build_deb: $(1)=deb-arch $(2)=GOARCH $(3)=GOARM(optional)
define build_deb
	@command -v dpkg-deb >/dev/null 2>&1 || { echo "ERROR: dpkg-deb not found (install the 'dpkg' package)"; exit 1; }
	@mkdir -p $(BUILD_DIR)
	@rm -rf "$(BUILD_DIR)/$(APP)_$(VERSION)_$(1)"
	@mkdir -p "$(BUILD_DIR)/$(APP)_$(VERSION)_$(1)/usr/bin"
	@cp -r DEBIAN "$(BUILD_DIR)/$(APP)_$(VERSION)_$(1)/DEBIAN"
	CGO_ENABLED=0 GOOS=linux GOARCH=$(2) $(if $(3),GOARM=$(3),) \
		$(GO) build -trimpath -ldflags "$(LDFLAGS)" -o "$(BUILD_DIR)/$(APP)_$(VERSION)_$(1)/usr/bin/$(APP)" $(PKG)
	@chmod 0755 "$(BUILD_DIR)/$(APP)_$(VERSION)_$(1)/usr/bin/$(APP)"
	@sed -i "s/_version_/$(VERSION)/g" "$(BUILD_DIR)/$(APP)_$(VERSION)_$(1)/DEBIAN/control"
	@sed -i "s/^Architecture: .*/Architecture: $(1)/" "$(BUILD_DIR)/$(APP)_$(VERSION)_$(1)/DEBIAN/control"
	@sed -i "s/_installed_size_/$$(du -k -s "$(BUILD_DIR)/$(APP)_$(VERSION)_$(1)/usr" | cut -f1)/" "$(BUILD_DIR)/$(APP)_$(VERSION)_$(1)/DEBIAN/control"
	cd $(BUILD_DIR) && dpkg-deb --build -Z gzip --root-owner-group "$(APP)_$(VERSION)_$(1)"
	@echo ">> $(BUILD_DIR)/$(APP)_$(VERSION)_$(1).deb"
endef

# Reproducible timestamps in packages: the last commit's time, unless given.
SOURCE_DATE_EPOCH ?= $(shell git log -1 --format=%ct 2>/dev/null || echo 0)
export SOURCE_DATE_EPOCH

DOCKER        ?= docker
BUILDER_IMAGE ?= s3duck-tui-builder

.DEFAULT_GOAL := help

.PHONY: help
help:
	@echo "s3duck-tui build targets (VERSION=$(VERSION)):"
	@echo "  make all                - EVERYTHING (binaries, debs, rpms, freebsd pkg,"
	@echo "                             windows installer) in the hermetic Docker builder"
	@echo "  make release            - same as all, but on this host (needs dpkg-deb,"
	@echo "                             rpmbuild, makensis)"
	@echo "  make binaries           - all binary build types into $(DIST_DIR)/"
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
	@echo "  make builder-image      - (re)build the hermetic builder image"
	@echo "  make test | test-race | check | staticcheck | vet | fmt | tidy | clean"
	@echo "  make test-integration   - tagged suite against a throwaway MinIO in Docker"
	@echo "  make e2e                - the real binary, in tmux, against MinIO, all in Docker"

.PHONY: tidy
tidy:
	$(GO) mod tidy

.PHONY: fmt
fmt:
	$(GO) fmt ./...

.PHONY: vet
vet:
	$(GO) vet ./...

.PHONY: test
test:
	$(GO) test ./...

.PHONY: test-race
test-race:
	$(GO) test -race -count=1 ./...

# Integration tests need a live S3 endpoint. This target brings MinIO up in
# Docker, runs the tagged suite against it, and tears it down again. To use an
# endpoint you already have, set S3DUCK_TEST_ENDPOINT and run test-integration-run.
#
# The image is the one CI pins (see .github/workflows/ci.yml for why it is this
# rebuild of MinIO's final community release rather than quay.io/minio/minio).
MINIO_IMAGE     ?= alpine/minio:RELEASE.2025-10-15T17-29-55Z
MINIO_CONTAINER ?= s3duck-test-minio
MINIO_PORT      ?= 19000

# The tmpfs is needed, not an optimisation: the image runs as a non-root user
# (uid 100, gid 101), and a /data in the container's own layer is root-owned,
# so the server would die with "file access denied". The S3DUCK_TEST_* keys
# match the container's root user, overriding any set for another endpoint.
.PHONY: test-integration
test-integration:
	@docker rm -f $(MINIO_CONTAINER) >/dev/null 2>&1 || true
	docker run -d --name $(MINIO_CONTAINER) -p $(MINIO_PORT):9000 \
		--tmpfs /data:uid=100,gid=101,mode=0750 \
		-e MINIO_ROOT_USER=minioadmin -e MINIO_ROOT_PASSWORD=minioadmin \
		$(MINIO_IMAGE) server /data --address :9000
	@echo "waiting for MinIO on :$(MINIO_PORT)..."
	@for i in $$(seq 1 60); do \
		curl -sf http://localhost:$(MINIO_PORT)/minio/health/live >/dev/null && exit 0; \
		sleep 1; \
	done; \
	echo "MinIO did not become ready in time" >&2; \
	docker logs $(MINIO_CONTAINER) || true; \
	docker rm -f $(MINIO_CONTAINER) >/dev/null 2>&1 || true; \
	exit 1
	@S3DUCK_TEST_ENDPOINT=http://localhost:$(MINIO_PORT) \
		S3DUCK_TEST_ACCESS_KEY=minioadmin S3DUCK_TEST_SECRET_KEY=minioadmin \
		S3DUCK_TEST_REGION=us-east-1 \
		$(GO) test -tags integration -count=1 -v ./... ; \
		status=$$? ; \
		docker rm -f $(MINIO_CONTAINER) >/dev/null 2>&1 || true ; \
		exit $$status

# Run the tagged suite against whatever S3DUCK_TEST_ENDPOINT points at.
.PHONY: test-integration-run
test-integration-run:
	$(GO) test -tags integration -count=1 -v ./...

# The end-to-end suite: the real binary, driven through tmux, against a real
# MinIO — both in containers on a private network, torn down afterwards (see
# e2e/run.sh). Narrow it with E2E_RUN, a go test -run pattern:
#   make e2e E2E_RUN=Undo
E2E_RUN ?=

.PHONY: e2e
e2e:
	./e2e/run.sh $(if $(E2E_RUN),-run '$(E2E_RUN)')

.PHONY: staticcheck
staticcheck:
	staticcheck ./...

# CI's lint-and-test job in one target, minus staticcheck (see the staticcheck
# target; CI pins its version). The integration suite is test-integration.
.PHONY: check
check:
	@test -z "$$(gofmt -l .)" || { echo "not gofmt-clean:"; gofmt -l .; exit 1; }
	$(GO) vet ./...
	$(GO) vet -tags integration ./...
	$(GO) vet -tags e2e ./...
	$(GO) build ./...
	$(GO) test -race -count=1 ./...

.PHONY: run
run:
	$(GO) run $(PKG)

.PHONY: clean
clean:
	rm -rf $(BUILD_DIR) $(DIST_DIR) $(APP)

# Inside the builder image (S3DUCK_BUILDER=1) `all` is the release itself;
# on a host it builds the image and runs the release in it, offline.
.PHONY: all
ifeq ($(S3DUCK_BUILDER),1)
all: release
else
all: builder-image
	$(DOCKER) run --rm --network none --hostname s3duck-builder \
		-u "$$(id -u):$$(id -g)" \
		-v "$(CURDIR):/src" -w /src \
		-e SOURCE_DATE_EPOCH=$(SOURCE_DATE_EPOCH) \
		$(BUILDER_IMAGE) make release VERSION=$(VERSION)
	@echo
	@echo "== artifacts =="
	@ls -1 $(DIST_DIR)/* $(BUILD_DIR)/*.deb $(BUILD_DIR)/*.rpm $(BUILD_DIR)/*.pkg $(BUILD_DIR)/*-setup.exe
endif

.PHONY: builder-image
builder-image:
	$(DOCKER) build -f packaging/Dockerfile -t $(BUILDER_IMAGE) .

.PHONY: release
release: binaries debs rpms freebsd-pkg windows-installer

.PHONY: binaries
binaries: x86_64 x86_64-static freebsd-x86_64 uconsole pizero2w pizero2w-armhf licheerv darwin windows

.PHONY: x86_64
x86_64:
	$(call go_build,linux,amd64,$(APP)-$(VERSION)-linux-amd64,1)

# underscore alias (matches the name used in the request)
.PHONY: x86_64_static
x86_64_static: x86_64-static

.PHONY: x86_64-static
x86_64-static:
	$(call go_build,linux,amd64,$(APP)-$(VERSION)-linux-amd64-static,0)

.PHONY: freebsd-x86_64
freebsd-x86_64:
	$(call go_build,freebsd,amd64,$(APP)-$(VERSION)-freebsd-amd64,0)

.PHONY: uconsole
uconsole:
	$(call go_build,linux,arm64,$(APP)-$(VERSION)-uconsole-linux-arm64,0)

.PHONY: pizero2w
pizero2w:
	$(call go_build,linux,arm64,$(APP)-$(VERSION)-pizero2w-linux-arm64,0)

.PHONY: pizero2w-armhf
pizero2w-armhf:
	$(call go_build,linux,arm,$(APP)-$(VERSION)-pizero2w-linux-armv7,0,7)

.PHONY: licheerv
licheerv:
	$(call go_build,linux,riscv64,$(APP)-$(VERSION)-licheerv-linux-riscv64,0)

.PHONY: darwin
darwin:
	$(call go_build,darwin,amd64,$(APP)-$(VERSION)-darwin-amd64,0)
	$(call go_build,darwin,arm64,$(APP)-$(VERSION)-darwin-arm64,0)

.PHONY: windows
windows:
	$(call go_build,windows,amd64,$(APP)-$(VERSION)-windows-amd64.exe,0)

.PHONY: debs
debs: deb-amd64 deb-arm64 deb-armhf deb-riscv64

.PHONY: deb-amd64
deb-amd64:
	$(call build_deb,amd64,amd64)

# arm64 deb works for both ClockworkPi uConsole (CM4) and Pi Zero 2 W (64-bit).
.PHONY: deb-arm64
deb-arm64:
	$(call build_deb,arm64,arm64)

# armhf deb for 32-bit Raspberry Pi OS on the Pi Zero 2 W.
.PHONY: deb-armhf
deb-armhf:
	$(call build_deb,armhf,arm,7)

# riscv64 deb for the LicheeRV Nano (W).
.PHONY: deb-riscv64
deb-riscv64:
	$(call build_deb,riscv64,riscv64)

# rpm_build: $(1)=rpm-arch $(2)=GOARCH $(3)=GOARM(optional)
# The binary is cross-built here; rpmbuild only packages it (see the spec).
define rpm_build
	@command -v rpmbuild >/dev/null 2>&1 || { echo "ERROR: rpmbuild not found (install 'rpm', or use 'make all' for the Docker build)"; exit 1; }
	@rm -rf "$(BUILD_DIR)/rpm-$(1)"
	@mkdir -p "$(BUILD_DIR)/rpm-$(1)"
	CGO_ENABLED=0 GOOS=linux GOARCH=$(2) $(if $(3),GOARM=$(3),) \
		$(GO) build -trimpath -ldflags "$(LDFLAGS)" -o "$(BUILD_DIR)/rpm-$(1)/$(APP)" $(PKG)
	rpmbuild -bb --quiet --target $(1)-linux \
		--define "_topdir $(CURDIR)/$(BUILD_DIR)/rpm-$(1)/top" \
		--define "_rpmdir $(CURDIR)/$(BUILD_DIR)" \
		--define "_build_name_fmt %%{NAME}-%%{VERSION}-%%{RELEASE}.%%{ARCH}.rpm" \
		--define "_buildhost s3duck-builder" \
		--define "_s3duck_version $(VERSION)" \
		--define "_s3duck_bin $(CURDIR)/$(BUILD_DIR)/rpm-$(1)/$(APP)" \
		--define "use_source_date_epoch_as_buildtime 1" \
		--define "clamp_mtime_to_source_date_epoch 1" \
		packaging/rpm/$(APP).spec
	@echo ">> $(BUILD_DIR)/$(APP)-$(VERSION)-1.$(1).rpm"
endef

.PHONY: rpms
rpms: rpm-x86_64 rpm-aarch64 rpm-armv7hl rpm-riscv64

.PHONY: rpm-x86_64
rpm-x86_64:
	$(call rpm_build,x86_64,amd64)

.PHONY: rpm-aarch64
rpm-aarch64:
	$(call rpm_build,aarch64,arm64)

.PHONY: rpm-armv7hl
rpm-armv7hl:
	$(call rpm_build,armv7hl,arm,7)

.PHONY: rpm-riscv64
rpm-riscv64:
	$(call rpm_build,riscv64,riscv64)

.PHONY: freebsd-pkg
freebsd-pkg: freebsd-x86_64
	packaging/freebsd/mkpkg.sh $(DIST_DIR)/$(APP)-$(VERSION)-freebsd-amd64 $(VERSION) \
		$(BUILD_DIR)/$(APP)-$(VERSION)-freebsd-amd64.pkg amd64

.PHONY: windows-installer
windows-installer: windows
	@command -v makensis >/dev/null 2>&1 || { echo "ERROR: makensis not found (install 'nsis', or use 'make all' for the Docker build)"; exit 1; }
	@mkdir -p $(BUILD_DIR)
	makensis -V2 -DVERSION=$(VERSION) \
		-DEXE=$(CURDIR)/$(DIST_DIR)/$(APP)-$(VERSION)-windows-amd64.exe \
		-DLICENSE=$(CURDIR)/LICENSE \
		-DOUTFILE=$(CURDIR)/$(BUILD_DIR)/$(APP)-$(VERSION)-windows-amd64-setup.exe \
		packaging/windows/$(APP).nsi
	@echo ">> $(BUILD_DIR)/$(APP)-$(VERSION)-windows-amd64-setup.exe"
