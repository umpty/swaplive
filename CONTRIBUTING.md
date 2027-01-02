# Contributing

This project follows the [umpty handbook](https://github.com/umpty/handbook). Read `process.md` there before the first change.

```sh
make check
```

runs the lint, tests and audit of CI. `make fmt` formats. A change is ready when `make check` passes.

## Requirements

- [Go](https://go.dev/dl/); the toolchain is pinned in `.go-version` and `make` fetches it
- make and `jq`
- A C compiler, which the race detector needs on Linux and Windows
- `make setup` installs the remaining tools into `.tools`

## Coverage

`COVERAGE` in `project.mk` is 80: the part of the program that makes users, writes units and talks to systemd (`internal/runner/systemd.go`, `internal/install`) needs root and systemd.

`make lint` runs the checks for Linux only: the program needs systemd, so `PLATFORMS` in `project.mk` and `.github/platforms` name Linux.
