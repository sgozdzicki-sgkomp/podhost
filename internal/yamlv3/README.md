# yamlv3

Kopia źródeł `gopkg.in/yaml.v3` v3.0.1 (https://github.com/go-yaml/yaml, tag v3.0.1,
commit patrz niżej), bez plików testowych. Licencja: MIT + Apache-2.0, patrz `LICENSE` i `NOTICE`.

Dołączona do repozytorium zamiast zależności z `go.mod`, żeby build nie wymagał pobierania
z `gopkg.in` i był w pełni odtwarzalny. Jedyna zmiana względem oryginału: brak testów.
Aktualizacja: skopiuj pliki z nowszego tagu i uruchom `go test ./...`.
Commit źródłowy: f6f7691b1fdeb513f56608cd2c32c51f8194bf51
