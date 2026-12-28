#!/usr/bin/env bash
# Build a FreeBSD pkg(8) package without FreeBSD's pkg tool:
#
#   packaging/freebsd/mkpkg.sh <binary> <version> <out.pkg> [arch] [completions-dir]
#
# A .pkg is a compressed tar whose first two members are +COMPACT_MANIFEST and
# +MANIFEST (UCL; JSON is valid UCL), followed by the files at their absolute
# install paths. +MANIFEST lists every file with its SHA-256 ("1$" = hex),
# which `pkg add` verifies on install.
#
# ABI defaults to FreeBSD:*:<arch>: the binary is static Go (CGO off) and runs
# on any supported FreeBSD release; set PKG_ABI to pin one, e.g. FreeBSD:14:amd64.
set -euo pipefail

bin="$1"
version="$2"
out="$3"
arch="${4:-amd64}"
completions="${5:-}"
abi="${PKG_ABI:-FreeBSD:*:${arch}}"

name=s3duck-tui
prefix=/usr/local
dest="${prefix}/bin/${name}"

stage="$(mktemp -d)"
trap 'rm -rf "$stage"' EXIT

install -D -m 0755 "$bin" "${stage}${dest}"
files=("$dest")
if [ -n "$completions" ]; then
    while read -r shell to; do
        install -D -m 0644 "$completions/$shell" "${stage}${prefix}/share/$to"
        files+=("${prefix}/share/$to")
    done <<EOF
bash bash-completion/completions/${name}
zsh zsh/site-functions/_${name}
fish fish/vendor_completions.d/${name}.fish
EOF
fi
flatsize=0
sums=""
for f in "${files[@]}"; do
    flatsize=$((flatsize + $(stat -c %s "${stage}${f}")))
    sums+="${sums:+,}\"${f}\":\"1\$$(sha256sum "${stage}${f}" | cut -d' ' -f1)\""
done

meta=$(cat <<EOF
"name":"${name}",
"origin":"sysutils/${name}",
"version":"${version}",
"comment":"Simple TUI client for S3",
"maintainer":"nexus.riot@gmail.com",
"www":"https://github.com/nexusriot/s3duck-tui",
"abi":"${abi}",
"arch":"${abi}",
"prefix":"${prefix}",
"flatsize":${flatsize},
"licenselogic":"single",
"licenses":["MIT"],
"categories":["sysutils"],
"desc":"s3duck-tui is a terminal user interface for browsing and managing\nS3-compatible object storage."
EOF
)

printf '{%s}\n' "$meta" > "${stage}/+COMPACT_MANIFEST"
printf '{%s,\n"files":{%s}}\n' "$meta" "$sums" > "${stage}/+MANIFEST"

# Manifests first (pkg reads metadata before payload), files under their
# absolute paths (-P keeps the leading slash the transform adds). Owner,
# order and mtime are fixed so the archive is reproducible.
mtime="@${SOURCE_DATE_EPOCH:-0}"
mkdir -p "$(dirname "$out")"
tar -C "$stage" -P --transform 's,^usr/,/usr/,' \
    --owner=0 --group=0 --numeric-owner --mtime="$mtime" \
    --format=pax --pax-option=exthdr.name=%d/PaxHeaders/%f,delete=atime,delete=ctime \
    -cf - +COMPACT_MANIFEST +MANIFEST "${files[@]#/}" | xz -6 -T1 > "$out"

echo ">> $out"
