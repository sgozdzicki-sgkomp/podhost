# podhost-agent – API

Agent nasłuchuje na gnieździe unixowym `/run/podhost/agent.sock` (root:podhost, 0660).
Dostęp mają tylko procesy z UID roota i użytkownika `podhost` (weryfikacja `SO_PEERCRED`,
nie da się jej podrobić nagłówkiem). Każde żądanie modyfikujące trafia do journald
(`journalctl -u podhost-agent | grep audit`).

    S="--unix-socket /run/podhost/agent.sock"

| Metoda | Ścieżka | Opis |
|---|---|---|
| GET | `/healthz` | `ok` |
| GET | `/v1/accounts` | lista kont zarządzanych |
| POST | `/v1/accounts` | utwórz konto lokalne (`useradd`) i skonfiguruj |
| GET | `/v1/accounts/{name}` | rekord konta |
| POST | `/v1/accounts/{name}/adopt` | przejmij istniejące konto z NSS (LDAP/sssd) |
| PUT | `/v1/accounts/{name}/limits` | zastąp limity zasobów |
| DELETE | `/v1/accounts/{name}[?purge=true]` | wyłącz/usuń konto |

Kody: 200/201/204 sukces, 400 błędne dane, 403 obcy peer, 404 brak, 409 konflikt, 500 błąd wewnętrzny
(szczegóły tylko w logu).

## Przykłady

    # konto lokalne z limitami
    sudo curl $S -X POST http://x/v1/accounts \
      -d '{"name":"alice","limits":{"memory_max":"512M","cpu_quota":"50%","tasks_max":"256","io_weight":100}}'

    # konto z LDAP (musi być widoczne w `getent passwd` i mieścić się w zakresie UID agenta)
    sudo curl $S -X POST http://x/v1/accounts/bob/adopt -d '{"limits":{"memory_max":"1G"}}'

    # zmiana limitów (zastępuje wszystkie poprzednie)
    sudo curl $S -X PUT http://x/v1/accounts/alice/limits -d '{"memory_max":"1G","cpu_quota":"100%"}'

    # usunięcie konta bez kasowania danych / razem z katalogiem domowym
    sudo curl $S -X DELETE http://x/v1/accounts/alice
    sudo curl $S -X DELETE 'http://x/v1/accounts/alice?purge=true'

## Co robi `POST /v1/accounts`

1. Walidacja nazwy (`^[a-z][a-z0-9_-]{1,30}$`, bez nazw zarezerwowanych) i limitów.
2. `useradd --create-home --user-group -K UID_MIN=.. -K UID_MAX=..` – UID z zakresu agenta, konto bez hasła.
3. Katalog domowy `0700`.
4. Wpis w `/etc/subuid` i `/etc/subgid`: `start = SUBID_BASE + (uid-UID_MIN)*SUBID_COUNT`.
   Wpisy dopisane automatycznie przez `useradd` są zastępowane; nachodzenie na cudzy zakres = 409.
5. `loginctl enable-linger` – kontenery działają bez zalogowanego użytkownika.
6. `systemctl set-property user-UID.slice MemoryMax= CPUQuota= TasksMax= IOWeight=`.
7. Rekord w `/var/lib/podhost-agent/accounts/<name>.json`.

Błąd na dowolnym kroku cofa wszystko (`userdel --remove`, wpisy subid, linger, limity).

## Zasady bezpieczeństwa

- Agent zarządza **wyłącznie** kontami z własnym rejestrem; `DELETE` na koncie bez rekordu to 404.
  Rejestr jest w katalogu niedostępnym dla panelu.
- Konta spoza zakresu UID (`root`, systemowe, zwykli użytkownicy) są odrzucane także przy `adopt`.
- Konta zewnętrzne (LDAP) są tylko „odpinane”: agent nigdy nie wywołuje dla nich `userdel`
  ani nie kasuje ich katalogu domowego.
- `DELETE` bez `purge` nie kasuje danych klienta.
- Polecenia są uruchamiane bez powłoki, ze stałym `PATH`, z limitem 30 s; wejście przechodzi
  walidację whitelistową.
- Operacje modyfikujące kończą się nawet po rozłączeniu klienta (brak stanu połowicznego).

## Znane ograniczenia

- Brak limitu dysku (quota XFS/project quota) – następny krok.
- `/etc/subuid` jest podmieniany atomowo, ale bez blokady zgodnej z `useradd`/`usermod`;
  równoległa ręczna edycja tych plików może się ścigać z agentem.
- Odczyt kont z NSS idzie przez `getent`; przy LDAP pilnuj, żeby sssd startował przed agentem
  (jednostka ma `After=nss-user-lookup.target`).
- Restart user managera po `set-property` nie jest wymuszany; limity działają od razu na aktywnym slice.
