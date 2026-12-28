# Kontenery, projekty compose i terminal w panelu

Klient po zalogowaniu do panelu tworzy kontenery (`/containers`) lub całe projekty z wklejonego
`docker-compose.yaml` (`/projects`), uruchamia je, zatrzymuje, czyta logi i otwiera w przeglądarce
powłokę wewnątrz działającego kontenera.

## Jak to działa

    przeglądarka ──HTTPS/WS──► panel (użytkownik podhost, bez uprawnień)
                                  │ gniazdo unixowe, SO_PEERCRED
                                  ▼
                               agent (root) ── setuid na UID klienta ──► jako klient:
                                                                         • zapis plików w ~/.config/containers/systemd, ~/.config/podhost, ~/podhost
                                                                         • systemctl --user (daemon-reload, start, stop, show)
                                                                         • podman logs / podman exec -it
                                  user@UID.service (systemd klienta) ──► Quadlet ──► rootless Podman

- **Quadlet.** Definicja kontenera to plik `.container`; Quadlet zamienia go w usługę
  `podhost-<nazwa>.service` w user managerze klienta. Dzięki `linger` kontenery startują razem z systemem.
- **Rejestr agenta jest źródłem prawdy** (`/var/lib/podhost-agent/{containers,projects}/<konto>.json`).
  Pliki na koncie klienta są z niego odtwarzane przy tworzeniu, starcie i restarcie, więc ręczne zmiany
  w nich są nadpisywane.
- **Wszystko, co dotyka plików klienta, wykonuje klient.** Agent nie zapisuje niczego w katalogu domowym
  jako root (atak przez symlink nie daje więcej niż uprawnienia samego klienta). Polecenia idą przez
  `setuid/setgid` na UID klienta, bez grup roota, ze środowiskiem jego sesji (`XDG_RUNTIME_DIR`, D-Bus).
- **Limity zasobów** konta (`MemoryMax`, `CPUQuota`, `TasksMax`) działają na `user-UID.slice`, czyli
  obejmują kontenery i procesy z terminala (`podman exec` dołącza do cgroupy kontenera).

## Pliki na koncie klienta

| Plik | Zawartość | Tryb |
|---|---|---|
| `~/.config/containers/systemd/podhost-<nazwa>.container` | definicja Quadlet | 0600 |
| `~/.config/containers/systemd/podhost-<projekt>.network` | sieć projektu | 0600 |
| `~/.config/podhost/env/podhost-<nazwa>.env` | zmienne środowiskowe (`NAZWA=wartość`) | 0600 |
| `~/podhost/<projekt>/docker-compose.yaml` | kopia wklejonego pliku | 0600 |
| `~/podhost/<projekt>/<katalog>` | bind mounty z `./katalog` | 0700 |

Zmienne środowiskowe są w osobnym pliku (`EnvironmentFile=`), a nie w definicji kontenera, żeby
dowolne wartości (hasła ze znakami `! # $ % "`) nie przechodziły przez cudzysłowy systemd, a sekrety
nie leżały w pliku unitu.

## Obrazy systemowe: komenda i tryb interaktywny

Obrazy takie jak `debian:trixie`, `ubuntu` czy `alpine` mają jako domyślne polecenie samą powłokę.
Bez terminala kończy ona pracę od razu z kodem 0, więc kontener „startuje i się zatrzymuje”.
Są dwa sposoby, żeby go utrzymać przy życiu:

- **Komenda** (pole „Komenda”): np. `sleep infinity` albo `tail -f /dev/null`. Zastępuje domyślne polecenie
  obrazu (CMD). Zapis jak w powłoce: `sh -c 'while true; do date; sleep 5; done'`. Panel rozbija napis na
  argumenty, a agent koduje je dla systemd (`$` i `%` są escape'owane, nie rozwijają się). Jeśli obraz ma
  własny ENTRYPOINT (np. nginx, wordpress), komenda jest do niego przekazywana jako argumenty.
- **Tryb interaktywny** (`--tty --interactive`): powłoka obrazu czeka na wejście, więc kontener działa; wchodzisz
  do niego terminalem z panelu. W pliku compose odpowiada temu `tty: true` / `stdin_open: true`.

## Projekty docker-compose

Wklejony plik jest tłumaczony na kontenery Quadlet w jednej sieci `podhost-<projekt>`; usługi widzą się
po nazwach (alias sieciowy = nazwa usługi), `depends_on` ustala kolejność startu, a `restart` mapuje się na
politykę restartu systemd.

**Wspierane:** `image`, `command`, `environment`, `volumes` (wolumeny nazwane z sekcji `volumes:` oraz
`./katalog:/cel[:ro|:z|:Z]`), `depends_on` (lista lub `condition: service_started`), `restart`,
`working_dir`, `user`, `tty`, `stdin_open`. Pomijane z ostrzeżeniem: `container_name`, `expose`, `labels`,
`platform`, `pull_policy`, `version`, `name`, `x-*`.

**Niewspierane (jeszcze):** `ports`, `build`, `env_file`, `entrypoint`, `healthcheck`, `networks`, `deploy`,
`links`, `tmpfs`, `secrets`, `configs`, interpolacja zmiennych (`${X}`; znak `$` zapisuj jako `$$`),
kotwice i aliasy YAML. Błędy są zbierane i pokazywane wszystkie naraz.

Nazwy: projekt 2-12 znaków `[a-z0-9-]`, usługa 1-18 znaków; nazwa kontenera to `<projekt>-<usługa>`.
Do limitu `PODHOST_MAX_CONTAINERS` liczą się wszystkie kontenery konta, także z projektów.
Usunięcie pojedynczej usługi projektu przez stronę kontenera jest zablokowane (zmień plik compose).
Aktualizacja pliku: błędny plik nie zmienia działającego projektu (poprzednia definicja jest przywracana);
usługi usunięte z pliku są zatrzymywane, a wolumeny zostają.

## Czy rootless Podman pozwala zamontować katalogi systemowe?

Częściowo. Rootless Podman uruchamia kontener jako UID klienta (przez user namespace), więc „root w kontenerze”
na hoście jest zwykłym użytkownikiem. Sprawdzone doświadczalnie na tym samym mechanizmie jądra: taki „root”
**nie** odczyta `/etc/shadow`, **nie** zapisze w `/etc` ani `/usr` i nie zmieni właściciela plików (sprawdzone
na koncie `nobody`: `Permission denied` / `Invalid argument`; odczyt plików czytelnych dla wszystkich, np. `/etc/passwd`, działa). Bind mount `/etc:/x` w kontenerze nie daje więc uprawnień roota.

Ale rootless **pozwala** na rzeczy, które nie są eskalacją do roota, tylko łamią **izolację między klientami**:

| Opcja compose | Co daje w rootless | Dlaczego blokujemy |
|---|---|---|
| bind mount ścieżki hosta (`/etc`, `/`, `/srv`, `/var/www`) | odczyt wszystkiego, co czytelne dla UID klienta | pliki innych klientów, jeśli mają prawa `644`/`755`; konfiguracje usług |
| `network_mode: host` | sieć hosta | dostęp do `127.0.0.1` hosta: panel, bazy i usługi innych klientów |
| `pid: host` | widok procesów hosta | linie poleceń cudzych procesów (z hasłami w argumentach) |
| `privileged`, `cap_add`, `devices`, `security_opt`, `sysctls` | wyłączenie zabezpieczeń kontenera, urządzenia | rozszerzają powierzchnię ataku na jądro |
| `driver_opts` wolumenu (`type: none, o: bind, device: /etc`) | bind mount ścieżki hosta „tylnymi drzwiami” | omija zakaz ścieżek hosta |
| bind mount gniazd (np. systemowy D-Bus) | rozmowa z usługami hosta jako zwykły użytkownik | dostęp do informacji o innych użytkownikach |

Dlatego plik compose przechodzi **listę dozwolonych opcji** (domyślnie wszystko jest zabronione), a bind
mounty są możliwe wyłącznie z katalogu projektu klienta `~/podhost/<projekt>/`. Wolumeny nazwane są
zarządzane przez Podmana w katalogu domowym klienta.

**Ważne zastrzeżenie.** Sprawdzenie ścieżek nie jest granicą bezpieczeństwa, bo klient może w swoim katalogu
projektu utworzyć dowiązanie symboliczne do `/etc` (np. z kontenera) i podać je jako źródło bind mounta.
Agent przed każdym startem sprawdza `realpath` źródeł (jako klient) i odmawia, jeśli wskazują poza projekt,
ale między sprawdzeniem a startem klient mógłby dowiązanie podmienić. **Prawdziwą granicą są uprawnienia
UID klienta**, dlatego host trzeba utwardzić (poniżej): wtedy nawet udany bind mount niczego cennego nie odsłoni.

### Zalecane utwardzenie hosta (poza zakresem paczki)

- **Katalogi domowe `0700`**: agent robi to dla kont, które tworzy; dla kont z LDAP ustaw `HOME_MODE 0700`
  w `/etc/login.defs` lub na serwerze plików. Bez tego klient odczyta pliki innych klientów.
- **`/proc` z `hidepid=2`**: `proc /proc proc defaults,hidepid=2 0 0` w `/etc/fstab` (opcja `gid=` dla grupy,
  która ma widzieć wszystko, np. `systemd-journal`). Ukrywa cudze procesy także przed `pid: host`.
- **Nie trzymaj sekretów w plikach czytelnych dla wszystkich**: katalogi `/srv`, `/var/www`, `/opt` z prawami `644`.
- **SELinux (RHEL/Rocky/Alma)**: w trybie enforcing kontener w domenie `container_t` nie odczyta cudzych plików
  bez etykiety `container_file_t`, co dodatkowo ogranicza bind mounty. Zostaw włączony.
- Opcjonalnie: `InaccessiblePaths=` w drop-inie `user@.service` dla katalogów, których procesy użytkowników
  (a więc także kontenery) nie powinny widzieć.

## Terminal

`GET /containers/{nazwa}/shell` ładuje xterm.js, który otwiera WebSocket do panelu
(`/containers/{nazwa}/shell/ws`). Panel łączy się z agentem (`.../shell`), a agent uruchamia
`podman exec -it` na pseudoterminalu jako UID klienta i przekazuje bajty w obie strony.
Działa dla każdego działającego kontenera, także z projektów.

- Konto zawsze pochodzi z sesji, nigdy z żądania; kontener musi być w rejestrze tego konta i działać.
- Ochrona przed przejęciem połączenia z innej witryny: kontrola `Origin` i `Sec-Fetch-Site`, ciasteczko `SameSite=Lax`.
- Terminal zamyka się po wylogowaniu lub wygaśnięciu sesji (do 15 s), po bezczynności (`PODHOST_SHELL_IDLE`, 30 min),
  po czasie łącznym (`PODHOST_SHELL_MAX`, 4 h) i po wyjściu z powłoki.
- Limit terminali na konto: `PODHOST_MAX_SHELLS` (5). Każde otwarcie i zamknięcie jest w dzienniku agenta (`shell:`).
- Strona terminala ma osobną politykę CSP (`script-src 'self'`, `connect-src 'self'`; styl `'unsafe-inline'`,
  bo xterm wstawia elementy `<style>`). Pozostałe strony nie wykonują żadnych skryptów.
- Zamknięcie sesji: Ctrl-C + Ctrl-D, po 2 s SIGHUP, po kolejnych 2 s SIGKILL. Jeśli proces w kontenerze
  zignoruje HUP, może zostać do restartu kontenera.

## Ograniczenia tej wersji

- **System plików kontenera jest tymczasowy** (Quadlet uruchamia z `--rm --replace`). Trwałe dane tylko przez
  wolumeny (pole „ścieżka danych” lub `volumes` w compose).
- **Brak publikowania portów** i routingu domen: kontenery nie są jeszcze dostępne z zewnątrz (to zadanie warstwy edge).
- **Zatrzymanie nie jest trwałe po restarcie systemu**: usługa ma `WantedBy=default.target`.
- Brak edycji pojedynczego kontenera (usuń i utwórz ponownie), brak `ports`, `build`, `healthcheck`, `entrypoint` w compose.
- Obrazy z dowolnego rejestru są dozwolone; operator ogranicza nadużycia limitami cgroup konta.
- Administrator nie zarządza kontenerami klienta z panelu.
- Agent po restarcie rozłącza otwarte terminale.
- Parser YAML (`internal/yamlv3`, kopia `gopkg.in/yaml.v3` v3.0.1) jest dołączony do repozytorium; aktualizacje
  bezpieczeństwa trzeba przenosić ręcznie.

## Wymagania systemowe

`podman >= 4.4` (Quadlet), `uidmap` (`newuidmap`/`newgidmap`), `systemd` z działającym `user@UID.service`
(agent sam startuje go przed operacjami), `dbus-user-session` (Debian/Ubuntu), `coreutils` (`realpath`).
Jednostka agenta celowo nie ma `NoNewPrivileges`, `ProtectControlGroups` ani `ProtectKernelTunables`:
pierwsze blokuje `newuidmap`, pozostałe psują `podman exec` i limity.
Generowane pliki są sprawdzone na Quadlet z podmana 4.9.3 (Ubuntu 24.04, Rocky 9); aliasy sieciowe idą przez
`PodmanArgs=--network-alias`, bo klucze `NetworkAlias=` i `Entrypoint=` istnieją dopiero w podmanie 5.

## Test ręczny po instalacji

1. Jako administrator utwórz konto klienta z hasłem (`/accounts`) i wyloguj się.
2. Zaloguj się jako klient. Kontener: obraz `debian:trixie`, komenda `sleep infinity`, „Uruchom po utworzeniu”.
   Stan przejdzie z „uruchamianie…” na „działa”. „Otwórz terminal”: `id`, `cat /etc/os-release`.
3. Projekt: wklej plik z dwiema usługami (np. `mariadb` z wolumenem i `debian` z `command: sleep infinity`).
   W terminalu usługi `debian` sprawdź, że druga usługa jest widoczna po nazwie: `getent hosts db`.
4. Na serwerze sprawdź:

        UID=$(id -u alice)
        sudo -u alice env XDG_RUNTIME_DIR=/run/user/$UID systemctl --user status podhost-<nazwa>
        ls -l /home/alice/.config/containers/systemd/ /home/alice/.config/podhost/env/   # własność alice, tryb 0600
        sudo systemd-cgls /user.slice/user-$UID.slice                                     # kontenery w slice klienta
        journalctl -u podhost-agent -n 30                                                  # wpisy audit: i shell:

5. Wklej plik z `volumes: ['/etc:/host']` albo `privileged: true`: panel musi go odrzucić z listą problemów.
6. Ustaw limit pamięci 128M (administrator), w terminalu: `head -c 400M /dev/zero | tail -c 1`; proces ma zostać zabity.
7. Zrestartuj serwer: kontenery i projekty powinny wstać same.

## Rozwiązywanie problemów

| Objaw | Co sprawdzić |
|---|---|
| Kontener `debian` od razu „zatrzymany” | brak komendy i trybu interaktywnego (patrz wyżej) |
| Kontener zostaje w „uruchamianie…” | pobieranie obrazu; logi usługi na stronie kontenera; limit czasu startu 15 min |
| „Quadlet odrzucił definicję” | wersja podmana (`podman --version`, wymagane >= 4.4); `journalctl -b _COMM=quadlet-generat` |
| „bind mount … wskazuje poza katalog projektu” | w `~/podhost/<projekt>/` jest dowiązanie symboliczne poza projekt; usuń je |
| błąd `newuidmap` / `uid_map` | `ls -l /usr/bin/newuidmap` (setuid lub file capabilities), wpis konta w `/etc/subuid` |
| „Failed to connect to bus” | `systemctl status user@UID`, czy konto ma `linger` (`loginctl show-user alice`) |
| terminal rozłącza się od razu | `journalctl -u podhost-agent`; czy kontener ma `/bin/sh`; limit `PODHOST_MAX_SHELLS` |
| na RHEL/Rocky działa tylko jako root | SELinux: `ausearch -m avc -ts recent` |
