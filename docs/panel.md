# podhost-panel

Panel WWW: logowanie hasłem systemowym, lista kont, tworzenie/przejmowanie, limity zasobów,
zmiana hasła, usuwanie. Sam nie ma żadnych uprawnień – wszystko robi przez `podhost-agent`
(`docs/agent-api.md`). Brak JavaScriptu i zasobów zewnętrznych, więc CSP to `default-src 'none'`.

## Pierwsze logowanie

    sudo usermod -aG podhost-admin TWOJ_LOGIN     # grupa tworzona przez paczkę
    curl http://127.0.0.1:8080/healthz            # ok
    # zdalnie:
    ssh -L 8080:127.0.0.1:8080 TWOJ_LOGIN@serwer  # potem http://127.0.0.1:8080

Zaloguj się loginem i hasłem systemowym. Przynależność do grupy sprawdzana jest przy każdym
logowaniu (wyloguj się i zaloguj ponownie po zmianie grup).

## Role

| Rola | Kto | Co widzi |
|---|---|---|
| administrator | członek `podhost-admin` | `/accounts`: lista, tworzenie, przejmowanie, limity, hasła, usuwanie |
| klient | konto zarządzane przez agenta (z hasłem) | `/containers` i `/projects`: kontenery (z komendą i trybem interaktywnym), projekty z wklejonego docker-compose, logi, terminal w przeglądarce (`docs/containers.md`); `/me`: własne dane, limity, zmiana hasła |

Klient nigdy nie podaje nazwy konta w żądaniu – panel bierze ją z sesji.

## Za HTTPS (Caddy)

    panel.example.com {
        reverse_proxy 127.0.0.1:8080
    }

oraz w `/etc/podhost/panel.env`: `PODHOST_PANEL_TRUST_PROXY=true`
(ciasteczko dostaje wtedy flagę Secure, a limit prób liczy prawdziwe IP z `X-Forwarded-For`).
Nie wystawiaj panelu na `0.0.0.0` bez TLS i proxy. Caddy zachowuje nagłówek Host, którego panel
używa do sprawdzania Origin, i obsługuje WebSocket (terminal) bez dodatkowej konfiguracji.

## Zabezpieczenia

- Sesje: losowe 256-bitowe tokeny, ciasteczko `HttpOnly` + `SameSite=Lax` (+`Secure` za HTTPS),
  nowy token przy każdym logowaniu, wygasanie po 2 h bezczynności / 12 h łącznie.
- CSRF: token per sesja w każdym formularzu + odrzucanie żądań z obcym `Origin`/`Sec-Fetch-Site`.
- Limit nieudanych logowań: 10 na IP (panel) i 5 na konto (agent) w 10 minut.
- Usunięcie konta wymaga wpisania jego nazwy; katalog domowy kasowany tylko po zaznaczeniu opcji.
- Wszystkie szablony są auto-escapowane (`html/template`).

## Ograniczenia

- Sesje są w pamięci: restart panelu wylogowuje wszystkich.
- Brak logowania kont LDAP (patrz `docs/agent-api.md`).
- Brak domen, publikowania portów i routingu HTTP do kontenerów (warstwa edge). Szczegóły: `docs/containers.md`.
