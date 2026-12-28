# syntax=docker/dockerfile:1
#
# Build-only environment for deb/rpm packages. Nothing from this image is
# installed on target servers.
ARG GO_VERSION=1.23
FROM golang:${GO_VERSION}-bookworm

# nfpm builds deb and rpm packages from one manifest (packaging/nfpm.yaml),
# without rpmbuild or dpkg-buildpackage. Set its version with --build-arg NFPM_VERSION=...
ARG NFPM_VERSION=2.41.0

RUN apt-get update \
 && apt-get install -y --no-install-recommends \
        ca-certificates git make file gettext-base \
        dpkg-dev lintian rpm \
 && rm -rf /var/lib/apt/lists/*

RUN GOBIN=/usr/local/bin go install github.com/goreleaser/nfpm/v2/cmd/nfpm@v${NFPM_VERSION} \
 && rm -rf /go/pkg /root/.cache

RUN printf '#!/bin/sh\nexit 0\n' > /usr/local/bin/podman \
 && chmod +x /usr/local/bin/podman

ENV CGO_ENABLED=0 GOFLAGS=-buildvcs=false
WORKDIR /src
LABEL org.opencontainers.image.description="podhost package builder (deb/rpm)"
CMD ["bash", "scripts/build-packages.sh"]