# Kontenery i terminal w panelu

Klient po zalogowaniu do panelu (`/containers`) tworzy kontenery, uruchamia je, zatrzymuje,
czyta logi i otwiera w przeglądarce powłokę wewnątrz działającego kontenera.

## Jak to działa

    przeglądarka ──HTTPS/WS──► panel (użytkownik podhost, bez uprawnień)
                                  │ gniazdo unixowe, SO_PEERCRED
                                  ▼
                               agent (root) ── setuid na UID klienta ──► jako klient:
                                                                         • zapis ~/.config/containers/systemd/podhost-<nazwa>.container
                                                                         • systemctl --user (daemon-reload, start, stop, show)
                                                                         • podman logs / podman exec -it
                                  user@UID.service (systemd klienta) ──► Quadlet ──► rootless Podman

- **Quadlet.** Definicja kontenera to plik `.container`; Quadlet zamienia go w usługę
  `podhost-<nazwa>.service` w user managerze klienta. Dzięki `linger` kontenery startują razem z systemem.
- **Rejestr agenta jest źródłem prawdy** (`/var/lib/podhost-agent/containers/<konto>.json`).
  Plik `.container` jest z niego odtwarzany przy tworzeniu, starcie i restarcie, więc ręczne zmiany
  klienta w tym pliku są nadpisywane.
- **Wszystko, co dotyka plików klienta, wykonuje klient.** Agent nie zapisuje niczego w katalogu domowym
  jako root (atak przez symlink nie daje więcej niż uprawnienia samego klienta). Polecenia idą przez
  `setuid/setgid` na UID klienta, bez grup roota, ze środowiskiem jego sesji (`XDG_RUNTIME_DIR`, D-Bus).
- **Limity zasobów** konta (`MemoryMax`, `CPUQuota`, `TasksMax`) działają na `user-UID.slice`, czyli
  obejmują także kontenery i procesy uruchomione w terminalu (`podman exec` dołącza do cgroupy kontenera).

## Terminal

`GET /containers/{nazwa}/shell` ładuje xterm.js, który otwiera WebSocket do panelu
(`/containers/{nazwa}/shell/ws`). Panel łączy się z agentem (`.../shell`), a agent uruchamia
`podman exec -it` na pseudoterminalu jako UID klienta i przekazuje bajty w obie strony.

- Konto zawsze pochodzi z sesji, nigdy z żądania; kontener musi być w rejestrze tego konta i działać.
- Ochrona przed przejęciem połączenia z innej witryny: kontrola `Origin` i `Sec-Fetch-Site`, ciasteczko `SameSite=Lax`.
- Terminal zamyka się po wylogowaniu lub wygaśnięciu sesji (do 15 s), po bezczynności (`PODHOST_SHELL_IDLE`, 30 min),
  po czasie łącznym (`PODHOST_SHELL_MAX`, 4 h) i po wyjściu z powłoki.
- Limit terminali na konto: `PODHOST_MAX_SHELLS` (5). Każde otwarcie i zamknięcie jest w dzienniku agenta (`shell:`).
- Strona terminala ma osobną politykę CSP (`script-src 'self'`, `connect-src 'self'`; styl `'unsafe-inline'`,
  bo xterm wstawia elementy `<style>`). Pozostałe strony nie wykonują żadnych skryptów.
- Zamknięcie sesji: Ctrl-C + Ctrl-D, po 2 s SIGHUP, po kolejnych 2 s SIGKILL. Jeśli proces w kontenerze
  zignoruje HUP, może zostać do restartu kontenera.

## Co wolno w formularzu

| Pole | Reguły |
|---|---|
| nazwa | `[a-z][a-z0-9-]`, 2-31 znaków |
| obraz | znaki `A-Za-z0-9._/:@-`; bez rejestru dostaje `docker.io/` (`nginx` → `docker.io/library/nginx`) |
| zmienne | do 20; nazwa `[A-Za-z_][A-Za-z0-9_]*`; wartość tylko `A-Za-z0-9_@+=:,./-` (do 256 znaków) |
| ścieżka danych | znormalizowana ścieżka bezwzględna; montuje wolumen `podhost-<nazwa>-data` |

Zestaw znaków jest celowo wąski: nowa linia, cudzysłów, `%` albo `$` w wartości mogłyby zmienić
znaczenie pliku unitu (sprawdzone: nowa linia w wartości wstrzyknęłaby własną dyrektywę, np. `Exec=`).
Limit liczby kontenerów na konto: `PODHOST_MAX_CONTAINERS` (10).

## Ograniczenia tej wersji

- **System plików kontenera jest tymczasowy** (Quadlet uruchamia z `--rm --replace`). Trwałe dane tylko przez „ścieżkę danych”.
- **Brak publikowania portów** i routingu domen. Kontenery nie są jeszcze dostępne z zewnątrz; to zadanie dla
  warstwy edge (Caddy + gniazda unixowe/porty loopback).
- **Zatrzymanie nie jest trwałe po restarcie systemu**: usługa ma `WantedBy=default.target`, więc zatrzymany
  kontener wystartuje po reboocie.
- Brak przycisku „zatrzymaj i nie startuj po reboocie”, brak edycji kontenera (usuń i utwórz ponownie),
  brak montowania własnych katalogów i brak konfiguracji sieci.
- Obrazy z dowolnego rejestru są dozwolone; operator może ograniczyć nadużycia limitami cgroup konta.
- Administrator nie zarządza kontenerami klienta z panelu (strony `/containers` są tylko dla klientów).
- Agent po restarcie rozłącza otwarte terminale.

## Wymagania systemowe

`podman >= 4.4` (Quadlet), `uidmap` (`newuidmap`/`newgidmap`), `systemd` z działającym `user@UID.service`
(agent sam startuje go przed operacjami), `dbus-user-session` (Debian/Ubuntu). Jednostka agenta celowo nie ma
`NoNewPrivileges`, `ProtectControlGroups` ani `ProtectKernelTunables`: pierwsze blokuje `newuidmap`,
pozostałe psują `podman exec` i limity.

## Test ręczny po instalacji

1. Jako administrator utwórz konto klienta z hasłem (`/accounts`) i wyloguj się.
2. Zaloguj się jako klient, utwórz kontener `web` z obrazem `nginx:alpine`, „Uruchom po utworzeniu”.
   Stan przejdzie z „uruchamianie…” na „działa” (pierwsze pobranie obrazu trwa).
3. Kliknij „Otwórz terminal”; wpisz `id`, `ps`, `cat /etc/os-release`.
4. Na serwerze sprawdź:

        UID=$(id -u alice)
        sudo -u alice env XDG_RUNTIME_DIR=/run/user/$UID systemctl --user status podhost-web
        ls -l /home/alice/.config/containers/systemd/      # plik należy do alice, tryb 0600
        sudo systemd-cgls /user.slice/user-$UID.slice      # kontener leży w slice klienta
        journalctl -u podhost-agent -n 30                   # wpisy audit: i shell:

5. Ustaw limit pamięci 128M (administrator, strona konta), w terminalu uruchom
   `head -c 400M /dev/zero | tail -c 1` i sprawdź, że proces zostaje zabity.
6. Zrestartuj serwer: kontener powinien wstać sam.

## Rozwiązywanie problemów

| Objaw | Co sprawdzić |
|---|---|
| Kontener zostaje w „uruchamianie…” | pobieranie obrazu; logi usługi na stronie kontenera; limit czasu startu 15 min |
| „Quadlet odrzucił definicję” | wersja podmana (`podman --version`, wymagane >= 4.4); `journalctl -b _COMM=quadlet-generat` |
| błąd `newuidmap` / `uid_map` | `ls -l /usr/bin/newuidmap` (setuid lub file capabilities), wpis konta w `/etc/subuid` |
| „Failed to connect to bus” | `systemctl status user@UID`, czy konto ma `linger` (`loginctl show-user alice`) |
| terminal rozłącza się od razu | `journalctl -u podhost-agent`; czy kontener ma `/bin/sh`; limit `PODHOST_MAX_SHELLS` |
| na RHEL/Rocky działa tylko jako root | SELinux: agent (usługa systemowa) uruchamia procesy użytkowników w innej domenie niż sesja logowania; sprawdź `ausearch -m avc -ts recent` |
