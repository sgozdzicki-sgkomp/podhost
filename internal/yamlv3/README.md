# yamlv3

Copy of the `gopkg.in/yaml.v3` v3.0.1 sources (https://github.com/go-yaml/yaml,
tag v3.0.1; see the commit below), without test files. Licensed under MIT +
Apache-2.0; see `LICENSE` and `NOTICE`.

Vendored instead of being fetched as a `go.mod` dependency so builds do not
depend on `gopkg.in` being reachable and are fully reproducible. The only
change from upstream is that test files are omitted.
To update, copy the files from a newer tag and run `go test ./...`.
Upstream source commit: f6f7691b1fdeb513f56608cd2c32c51f8194bf51
