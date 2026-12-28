# The one image everything runs in: every build, lint and test target of the
# Makefile, the integration and end-to-end suites, and CI. Containers are
# started with networking disabled (the two suites that need a server get a
# private network with nothing else on it), so what they use is what is pinned
# here and nothing fetched later.
#
#   - The Go toolchain is the base image, pinned by digest. It matches go.mod's
#     `toolchain` line; move them together.
#   - apt resolves against snapshot.debian.org at the date the base image was
#     itself built from (see /etc/apt/sources.list.d/debian.sources in it), and
#     every package is pinned to an exact version, so a rebuild of this image
#     installs the same bytes years from now.
#   - Go modules, staticcheck among them (go.mod's `tool` line), are downloaded
#     and verified against go.sum here, at image build time; everything after
#     runs with GOPROXY=off and -mod=readonly.
FROM golang:1.27.5-trixie@sha256:9e90ede802d84ae4c908cea5ebd9751386bd5c925d94e51c45b38844341e4e50

ARG DEBIAN_SNAPSHOT=20261218T000000Z
RUN rm -f /etc/apt/sources.list.d/debian.sources \
 && for s in "debian trixie" "debian trixie-updates" "debian-security trixie-security"; do \
        set -- $s; \
        echo "deb [check-valid-until=no signed-by=/usr/share/keyrings/debian-archive-keyring.pgp] http://snapshot.debian.org/archive/$1/${DEBIAN_SNAPSHOT} $2 main"; \
    done > /etc/apt/sources.list \
 && apt-get -o Acquire::Retries=5 update \
 && apt-get -o Acquire::Retries=5 install -y --no-install-recommends \
        nsis=3.11-1 \
        rpm=4.20.1+dfsg-3 \
        tmux=3.5a-3 \
        xz-utils=5.8.1-1+deb13u2 \
 && rm -rf /var/lib/apt/lists/*

# Only go.mod / go.sum are in the build context (Dockerfile.dockerignore), so a
# source edit never invalidates this layer. The module cache is made readable
# to the unprivileged user the build runs as.
#
# go also wants to note the main module's own version there; that one directory
# is left writable so it does not warn on every run.
WORKDIR /deps
COPY go.mod go.sum ./
RUN go mod download && go mod verify && chmod -R a+rX /go/pkg/mod \
 && mkdir -p -m 1777 /cache /go/pkg/mod/cache/download/github.com/nexusriot

# The build runs as the invoking host user (so outputs are not root-owned),
# who has no home in the image: point everything writable at /tmp. The locale is
# for tmux, which draws the app's icons as "_" without a UTF-8 one.
ENV GOTOOLCHAIN=local \
    GOPROXY=off \
    GOFLAGS="-mod=readonly -buildvcs=false" \
    GOCACHE=/tmp/go-build \
    HOME=/tmp \
    LANG=C.UTF-8 \
    S3DUCK_BUILDER=1

# The tree is mounted here by the Makefile; nothing is copied in, so a build
# always packages the working tree.
WORKDIR /src
CMD ["make", "release"]
