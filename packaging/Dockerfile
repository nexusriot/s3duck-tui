# The hermetic release builder: `make all` builds this image and runs
# `make release` inside it with networking disabled (--network none), so every
# artifact comes from what is pinned here and nothing fetched at build time.
#
#   - The Go toolchain is the base image, pinned by digest. It matches go.mod's
#     `go 1.23` directive (the e2e runner pins the same series); move them
#     together.
#   - apt resolves against snapshot.debian.org at the date the base image was
#     itself built from (see /etc/apt/sources.list.d/debian.sources in it), and
#     every package is pinned to an exact version, so a rebuild of this image
#     installs the same bytes years from now.
#   - Go modules are downloaded and verified against go.sum here, at image
#     build time; the build itself runs with GOPROXY=off and -mod=readonly.
ARG GO_IMAGE=golang:1.23-bookworm@sha256:167053a2bb901972bf2c1611f8f52c44d5fe7e762e5cab213708d82c421614db
FROM ${GO_IMAGE}

ARG DEBIAN_SNAPSHOT=20250811T000000Z
RUN rm -f /etc/apt/sources.list.d/debian.sources \
 && echo "deb [check-valid-until=no] http://snapshot.debian.org/archive/debian/${DEBIAN_SNAPSHOT} bookworm main" > /etc/apt/sources.list \
 && apt-get update \
 && apt-get install -y --no-install-recommends \
        rpm=4.18.0+dfsg-1+deb12u1 \
        nsis=3.08-3+deb12u1 \
        xz-utils=5.4.1-1 \
 && rm -rf /var/lib/apt/lists/*

# Only go.mod / go.sum are in the build context (Dockerfile.dockerignore), so a
# source edit never invalidates this layer. The module cache is made readable
# to the unprivileged user the build runs as.
WORKDIR /deps
COPY go.mod go.sum ./
RUN go mod download && go mod verify && chmod -R a+rX /go/pkg/mod

# The build runs as the invoking host user (so outputs are not root-owned),
# who has no home in the image: point everything writable at /tmp.
ENV GOTOOLCHAIN=local \
    GOPROXY=off \
    GOFLAGS=-mod=readonly \
    GOCACHE=/tmp/go-build \
    HOME=/tmp \
    S3DUCK_BUILDER=1

# The tree is mounted here by the Makefile; nothing is copied in, so a build
# always packages the working tree.
WORKDIR /src
CMD ["make", "release"]
