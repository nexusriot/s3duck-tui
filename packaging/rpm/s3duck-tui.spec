# Binary-only RPM: the Makefile cross-compiles the Go binary (CGO off) and
# hands it in as %%{_s3duck_bin}; rpmbuild only stages and packages it, which is
# why --target can name any architecture without a cross toolchain.
#
#   rpmbuild -bb --target <rpm-arch>-linux \
#     --define '_s3duck_version X.Y.Z' --define '_s3duck_bin /abs/path' \
#     --define '_s3duck_completions /abs/dir' \
#     packaging/rpm/s3duck-tui.spec

# The binary is already stripped (-s -w); there is nothing for these to do,
# and they would try to run host tools against a foreign-architecture ELF.
%global debug_package %{nil}
%global __strip /bin/true
%global __os_install_post %{nil}
%global _build_id_links none

# xz rather than rpm 4.18's default zstd payload, so older rpm releases
# (RHEL/CentOS 7, SLES 12) can still install it.
%global _binary_payload w6.xzdio

Name:           s3duck-tui
Version:        %{_s3duck_version}
Release:        1
Summary:        Simple TUI client for S3
License:        MIT
URL:            https://github.com/nexusriot/s3duck-tui
Recommends:     (xclip or xsel or wl-clipboard)

%description
s3duck-tui is a terminal user interface for browsing and managing
S3-compatible object storage.

%install
install -D -m 0755 %{_s3duck_bin} %{buildroot}%{_bindir}/s3duck-tui
install -D -m 0644 %{_s3duck_completions}/bash %{buildroot}%{_datadir}/bash-completion/completions/s3duck-tui
install -D -m 0644 %{_s3duck_completions}/zsh %{buildroot}%{_datadir}/zsh/site-functions/_s3duck-tui
install -D -m 0644 %{_s3duck_completions}/fish %{buildroot}%{_datadir}/fish/vendor_completions.d/s3duck-tui.fish

%files
%{_bindir}/s3duck-tui
%{_datadir}/bash-completion/completions/s3duck-tui
%{_datadir}/zsh/site-functions/_s3duck-tui
%{_datadir}/fish/vendor_completions.d/s3duck-tui.fish
