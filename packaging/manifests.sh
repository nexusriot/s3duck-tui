#!/bin/sh
# Write the package-manager manifests for a release from its SHA256SUMS:
#
#   packaging/manifests.sh VERSION SHA256SUMS OUTDIR
#
#   s3duck-tui.rb    Homebrew formula (macOS and Linux)
#   PKGBUILD         AUR s3duck-tui-bin
#   s3duck-tui.json  Scoop manifest (Windows)
#
# They point at the files attached to the GitHub release of that version.
set -eu

version=$1 sums=$2 out=$3
repo=https://github.com/nexusriot/s3duck-tui
base=$repo/releases/download/v$version
app=s3duck-tui-$version
desc="Simple TUI client for S3"

# sum FILE: its checksum, or stop — a manifest without one is worse than none.
sum() {
	s=$(awk -v f="$1" '{ n = $2; sub(/.*\//, "", n); if (n == f) print $1 }' "$sums")
	[ -n "$s" ] || { echo "manifests.sh: $1 is not in $sums" >&2; exit 1; }
	echo "$s"
}

darwin_amd64=$(sum "$app-darwin-amd64")
darwin_arm64=$(sum "$app-darwin-arm64")
linux_amd64=$(sum "$app-linux-amd64-static")
linux_arm64=$(sum "$app-uconsole-linux-arm64")
linux_armv7=$(sum "$app-pizero2w-linux-armv7")
linux_riscv64=$(sum "$app-licheerv-linux-riscv64")
windows_amd64=$(sum "$app-windows-amd64.exe")

mkdir -p "$out"

cat > "$out/s3duck-tui.rb" <<EOF
class S3duckTui < Formula
  desc "$desc"
  homepage "$repo"
  version "$version"
  license "MIT"

  on_macos do
    on_arm do
      url "$base/$app-darwin-arm64"
      sha256 "$darwin_arm64"
    end
    on_intel do
      url "$base/$app-darwin-amd64"
      sha256 "$darwin_amd64"
    end
  end

  on_linux do
    on_arm do
      url "$base/$app-uconsole-linux-arm64"
      sha256 "$linux_arm64"
    end
    on_intel do
      url "$base/$app-linux-amd64-static"
      sha256 "$linux_amd64"
    end
  end

  def install
    bin.install Dir["s3duck-tui-*"].first => "s3duck-tui"
    generate_completions_from_executable(bin/"s3duck-tui", "completion")
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/s3duck-tui --version")
  end
end
EOF

cat > "$out/PKGBUILD" <<EOF
pkgname=s3duck-tui-bin
pkgver=$version
pkgrel=1
pkgdesc="$desc"
arch=('x86_64' 'aarch64' 'armv7h' 'riscv64')
url="$repo"
license=('MIT')
provides=('s3duck-tui')
conflicts=('s3duck-tui')
optdepends=('xclip: clipboard on X11' 'xsel: clipboard on X11' 'wl-clipboard: clipboard on Wayland')
source_x86_64=("s3duck-tui-\$pkgver-x86_64::$base/$app-linux-amd64-static")
source_aarch64=("s3duck-tui-\$pkgver-aarch64::$base/$app-uconsole-linux-arm64")
source_armv7h=("s3duck-tui-\$pkgver-armv7h::$base/$app-pizero2w-linux-armv7")
source_riscv64=("s3duck-tui-\$pkgver-riscv64::$base/$app-licheerv-linux-riscv64")
sha256sums_x86_64=('$linux_amd64')
sha256sums_aarch64=('$linux_arm64')
sha256sums_armv7h=('$linux_armv7')
sha256sums_riscv64=('$linux_riscv64')

package() {
	install -Dm755 "s3duck-tui-\$pkgver-\$CARCH" "\$pkgdir/usr/bin/s3duck-tui"
	"\$pkgdir/usr/bin/s3duck-tui" completion bash | install -Dm644 /dev/stdin "\$pkgdir/usr/share/bash-completion/completions/s3duck-tui"
	"\$pkgdir/usr/bin/s3duck-tui" completion zsh | install -Dm644 /dev/stdin "\$pkgdir/usr/share/zsh/site-functions/_s3duck-tui"
	"\$pkgdir/usr/bin/s3duck-tui" completion fish | install -Dm644 /dev/stdin "\$pkgdir/usr/share/fish/vendor_completions.d/s3duck-tui.fish"
}
EOF

cat > "$out/s3duck-tui.json" <<EOF
{
    "version": "$version",
    "description": "$desc",
    "homepage": "$repo",
    "license": "MIT",
    "architecture": {
        "64bit": {
            "url": "$base/$app-windows-amd64.exe#/s3duck-tui.exe",
            "hash": "$windows_amd64"
        }
    },
    "bin": "s3duck-tui.exe",
    "checkver": "github",
    "autoupdate": {
        "architecture": {
            "64bit": {
                "url": "$repo/releases/download/v\$version/s3duck-tui-\$version-windows-amd64.exe#/s3duck-tui.exe"
            }
        }
    }
}
EOF
echo ">> $out/"
