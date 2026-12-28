# The rules that do the work, included by the top-level Makefile when it runs
# inside the builder image (or on a host with NATIVE=1). Nothing here fetches
# anything: tools and modules are whatever the image, or the host, has.

BUILDINFO := github.com/nexusriot/s3duck-tui/internal/buildinfo
LDFLAGS ?= -s -w -X $(BUILDINFO).Commit=$(COMMIT) -X $(BUILDINFO).Epoch=$(SOURCE_DATE_EPOCH)

# go_build: $(1)=GOOS $(2)=GOARCH $(3)=output-name $(4)=CGO_ENABLED $(5)=GOARM(optional)
define go_build
	@mkdir -p $(DIST_DIR)
	CGO_ENABLED=$(4) GOOS=$(1) GOARCH=$(2) $(if $(5),GOARM=$(5),) \
		$(GO) build -trimpath -buildvcs=false -ldflags "$(LDFLAGS)" -o $(DIST_DIR)/$(3) $(PKG)
	@echo ">> $(DIST_DIR)/$(3)"
endef

# Shell completion scripts, printed by the program itself, run on the build
# machine whatever the package's architecture is.
COMPLETIONS := $(BUILD_DIR)/completions
.PHONY: completions
completions:
	@mkdir -p $(COMPLETIONS)
	@CGO_ENABLED=0 $(GO) build -trimpath -buildvcs=false -o $(COMPLETIONS)/$(APP) $(PKG)
	@for s in bash zsh fish; do $(COMPLETIONS)/$(APP) completion $$s > $(COMPLETIONS)/$$s || exit 1; done

# install_completions: $(1)=root of the package's files, at /usr
define install_completions
	@install -D -m 0644 $(COMPLETIONS)/bash "$(1)/share/bash-completion/completions/$(APP)"
	@install -D -m 0644 $(COMPLETIONS)/zsh "$(1)/share/zsh/vendor-completions/_$(APP)"
	@install -D -m 0644 $(COMPLETIONS)/fish "$(1)/share/fish/vendor_completions.d/$(APP).fish"
endef

# build_deb: $(1)=deb-arch $(2)=GOARCH $(3)=GOARM(optional)
define build_deb
	@command -v dpkg-deb >/dev/null 2>&1 || { echo "ERROR: dpkg-deb not found (install the 'dpkg' package)"; exit 1; }
	@mkdir -p $(BUILD_DIR)
	@rm -rf "$(BUILD_DIR)/$(APP)_$(VERSION)_$(1)"
	@mkdir -p "$(BUILD_DIR)/$(APP)_$(VERSION)_$(1)/usr/bin"
	@cp -r DEBIAN "$(BUILD_DIR)/$(APP)_$(VERSION)_$(1)/DEBIAN"
	CGO_ENABLED=0 GOOS=linux GOARCH=$(2) $(if $(3),GOARM=$(3),) \
		$(GO) build -trimpath -buildvcs=false -ldflags "$(LDFLAGS)" -o "$(BUILD_DIR)/$(APP)_$(VERSION)_$(1)/usr/bin/$(APP)" $(PKG)
	@chmod 0755 "$(BUILD_DIR)/$(APP)_$(VERSION)_$(1)/usr/bin/$(APP)"
	$(call install_completions,$(BUILD_DIR)/$(APP)_$(VERSION)_$(1)/usr)
	@sed -i "s/_version_/$(VERSION)/g" "$(BUILD_DIR)/$(APP)_$(VERSION)_$(1)/DEBIAN/control"
	@sed -i "s/^Architecture: .*/Architecture: $(1)/" "$(BUILD_DIR)/$(APP)_$(VERSION)_$(1)/DEBIAN/control"
	@sed -i "s/_installed_size_/$$(du -k -s "$(BUILD_DIR)/$(APP)_$(VERSION)_$(1)/usr" | cut -f1)/" "$(BUILD_DIR)/$(APP)_$(VERSION)_$(1)/DEBIAN/control"
	cd $(BUILD_DIR) && dpkg-deb --build -Z gzip --root-owner-group "$(APP)_$(VERSION)_$(1)"
	@echo ">> $(BUILD_DIR)/$(APP)_$(VERSION)_$(1).deb"
endef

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

# Run the tagged suite against whatever S3DUCK_TEST_ENDPOINT points at.
.PHONY: test-integration-run
test-integration-run:
	$(GO) test -tags integration -count=1 -v ./...

.PHONY: staticcheck
staticcheck:
	$(GO) tool staticcheck ./...

# CI's lint-and-test job in one target. The integration suite is
# test-integration.
.PHONY: check
check:
	@test -z "$$(gofmt -l .)" || { echo "not gofmt-clean:"; gofmt -l .; exit 1; }
	$(GO) vet ./...
	$(GO) vet -tags integration ./...
	$(GO) vet -tags e2e ./...
	$(GO) tool staticcheck ./...
	$(GO) build ./...
	$(GO) test -race -count=1 ./...

.PHONY: release
release: binaries debs rpms freebsd-pkg windows-installer
	sha256sum $$(ls -d $(DIST_DIR)/$(APP)-$(VERSION)-* $(BUILD_DIR)/$(APP)[-_]$(VERSION)[-_]*.deb \
		$(BUILD_DIR)/$(APP)-$(VERSION)-*.rpm $(BUILD_DIR)/$(APP)-$(VERSION)-*.pkg \
		$(BUILD_DIR)/$(APP)-$(VERSION)-*-setup.exe | LC_ALL=C sort) > SHA256SUMS

# Homebrew, AUR and Scoop manifests for the release `make all` just built.
.PHONY: manifests
manifests:
	packaging/manifests.sh $(VERSION) SHA256SUMS $(BUILD_DIR)/manifests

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
deb-amd64: completions
	$(call build_deb,amd64,amd64)

# arm64 deb works for both ClockworkPi uConsole (CM4) and Pi Zero 2 W (64-bit).
.PHONY: deb-arm64
deb-arm64: completions
	$(call build_deb,arm64,arm64)

# armhf deb for 32-bit Raspberry Pi OS on the Pi Zero 2 W.
.PHONY: deb-armhf
deb-armhf: completions
	$(call build_deb,armhf,arm,7)

# riscv64 deb for the LicheeRV Nano (W).
.PHONY: deb-riscv64
deb-riscv64: completions
	$(call build_deb,riscv64,riscv64)

# rpm_build: $(1)=rpm-arch $(2)=GOARCH $(3)=GOARM(optional)
# The binary is cross-built here; rpmbuild only packages it (see the spec).
define rpm_build
	@command -v rpmbuild >/dev/null 2>&1 || { echo "ERROR: rpmbuild not found (install 'rpm', or use 'make all' for the Docker build)"; exit 1; }
	@rm -rf "$(BUILD_DIR)/rpm-$(1)"
	@mkdir -p "$(BUILD_DIR)/rpm-$(1)"
	CGO_ENABLED=0 GOOS=linux GOARCH=$(2) $(if $(3),GOARM=$(3),) \
		$(GO) build -trimpath -buildvcs=false -ldflags "$(LDFLAGS)" -o "$(BUILD_DIR)/rpm-$(1)/$(APP)" $(PKG)
	rpmbuild -bb --quiet --nodeps --target $(1)-linux \
		--dbpath "$(CURDIR)/$(BUILD_DIR)/rpm-$(1)/db" \
		--define "_topdir $(CURDIR)/$(BUILD_DIR)/rpm-$(1)/top" \
		--define "_rpmdir $(CURDIR)/$(BUILD_DIR)" \
		--define "_build_name_fmt %%{NAME}-%%{VERSION}-%%{RELEASE}.%%{ARCH}.rpm" \
		--define "_buildhost s3duck-builder" \
		--define "_s3duck_version $(VERSION)" \
		--define "_s3duck_bin $(CURDIR)/$(BUILD_DIR)/rpm-$(1)/$(APP)" \
		--define "_s3duck_completions $(CURDIR)/$(COMPLETIONS)" \
		--define "use_source_date_epoch_as_buildtime 1" \
		--define "build_mtime_policy clamp_to_source_date_epoch" \
		packaging/rpm/$(APP).spec
	@echo ">> $(BUILD_DIR)/$(APP)-$(VERSION)-1.$(1).rpm"
endef

.PHONY: rpms
rpms: rpm-x86_64 rpm-aarch64 rpm-armv7hl rpm-riscv64

.PHONY: rpm-x86_64
rpm-x86_64: completions
	$(call rpm_build,x86_64,amd64)

.PHONY: rpm-aarch64
rpm-aarch64: completions
	$(call rpm_build,aarch64,arm64)

.PHONY: rpm-armv7hl
rpm-armv7hl: completions
	$(call rpm_build,armv7hl,arm,7)

.PHONY: rpm-riscv64
rpm-riscv64: completions
	$(call rpm_build,riscv64,riscv64)

.PHONY: freebsd-pkg
freebsd-pkg: freebsd-x86_64 completions
	packaging/freebsd/mkpkg.sh $(DIST_DIR)/$(APP)-$(VERSION)-freebsd-amd64 $(VERSION) \
		$(BUILD_DIR)/$(APP)-$(VERSION)-freebsd-amd64.pkg amd64 $(COMPLETIONS)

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
