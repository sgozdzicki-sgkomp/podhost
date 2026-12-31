# Third-Party Components

| Component | Version | License | Location |
|---|---|---|---|
| go-yaml `yaml.v3` | v3.0.1 (sources, without tests) | MIT + Apache-2.0 | `internal/yamlv3/` (`LICENSE`, `NOTICE`) |
| xterm.js (`@xterm/xterm`) | 5.5.0 | MIT | `internal/panel/static/vendor/` (`LICENSE-xterm.txt`) |
| xterm addon-fit (`@xterm/addon-fit`) | 0.10.0 | MIT | `internal/panel/static/vendor/addon-fit.js` |
| `github.com/coder/websocket` | v1.8.12 | ISC | dependency in `go.mod` |
| `golang.org/x/term` | v0.29.0 | BSD-3-Clause | dependency in `go.mod` |
| `golang.org/x/sys` | v0.30.0 | BSD-3-Clause | transitive dependency in `go.mod` |

`yaml.v3` is vendored as source files because `gopkg.in` can be unreachable in build environments; keeping the source in-tree also gives a reproducible build. When updating, copy the files from a newer tag and run `go test ./...`.

The Go `x/term` and `x/sys` modules are Copyright The Go Authors. Their
BSD-3-Clause license text is included in packages at
`/usr/share/doc/podhost/licenses/golang-x/LICENSE`.