# podhost – building deb/rpm packages

Everything is built inside a container (`build/Dockerfile`: Go + nfpm + lintian + rpm).
The host only needs Docker and make.

    make packages            # deb + rpm, amd64 + arm64  -> dist/
    make deb                 # deb only
    make rpm ARCHES=amd64    # rpm x86_64 only
    make lint                # lintian + package contents
    make test                # install/remove on Debian, Ubuntu, Rocky, Alma
    make shell               # shell in the builder container
    make VERSION=1.2.3 packages

The version defaults to `git describe`. `DOCKER=podman` also works.

## Targets
- deb: Debian 13 (trixie), Ubuntu 24.04+ (Quadlet requires podman >= 4.4; Debian 12 ships 4.3)
- rpm: RHEL/Rocky/Alma 9+, Fedora

## Package layout
- `/usr/bin/podhost-panel`, `/usr/libexec/podhost/podhost-agent`
- `/usr/lib/systemd/system/podhost-{agent,panel}.service`
- `/etc/podhost/{agent,panel}.env` (config|noreplace)
- system user `podhost`, `/var/lib/podhost`

## To be filled in
Maintainer, homepage and license in `packaging/nfpm.yaml` and `packaging/copyright`.

## Go tests

    make gotest              # go vet + go test in the builder container

`make packages` runs the same tests before building (skip with `SKIP_TESTS=1`).

## Panel and agent

Containers, system images (command, interactive mode), docker-compose projects, the in-browser terminal
and the mount security model: `docs/containers.md`. Bundled third-party components: `THIRD_PARTY.md`.

Panel: `docs/panel.md` (login, roles, HTTPS).

API, security model and examples: `docs/agent-api.md`.
