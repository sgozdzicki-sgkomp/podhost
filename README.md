# podhost – budowanie paczek deb/rpm

Wszystko buduje się w kontenerze (`build/Dockerfile`: Go + nfpm + lintian + rpm).
Na hoście potrzebny jest tylko Docker i make.

    make packages            # deb + rpm, amd64 + arm64  -> dist/
    make deb                 # tylko deb
    make rpm ARCHES=amd64    # tylko rpm x86_64
    make lint                # lintian + zawartość paczek
    make test                # instalacja/usunięcie w Debian, Ubuntu, Rocky, Alma
    make shell               # powłoka w buildzie
    make VERSION=1.2.3 packages

Wersja domyślnie z `git describe`. `DOCKER=podman` też działa.

## Cele
- deb: Debian 13 (trixie), Ubuntu 24.04+ (Quadlet wymaga podmana >= 4.4; Debian 12 ma 4.3)
- rpm: RHEL/Rocky/Alma 9+, Fedora

## Układ paczki
- `/usr/bin/podhost-panel`, `/usr/libexec/podhost/podhost-agent`
- `/usr/lib/systemd/system/podhost-{agent,panel}.service`
- `/etc/podhost/{agent,panel}.env` (config|noreplace)
- użytkownik systemowy `podhost`, `/var/lib/podhost`

## Do uzupełnienia
Maintainer, homepage i licencja w `packaging/nfpm.yaml` oraz `packaging/copyright`.

## Testy Go

    make gotest              # go vet + go test w kontenerze buildera

`make packages` uruchamia te same testy przed budową (pomiń: `SKIP_TESTS=1`).

## Panel i agent

Panel: `docs/panel.md` (logowanie, role, HTTPS).

API, model bezpieczeństwa i przykłady: `docs/agent-api.md`.
