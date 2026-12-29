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

`COVERAGE` in `project.mk` is 80. The part of the program that makes users, writes units and talks to systemd (`internal/runner/systemd.go`, `internal/install`) needs root and systemd, so `make test` covers it with stub tools and the rest of the checks run in a real container instead:

```sh
tests/lab/run.sh first fifty back ssh secrets isolation printed
tests/lab/run.sh diskfull
tests/lab/run.sh first restart cut update before_reboot RESTART after_reboot
tests/lab/run.sh first back ssh certs
```

`tests/lab/run.sh` needs Docker. It builds the program for the architecture of the Docker host, starts one container with systemd (1 CPU, 2 GB), runs the named scenarios of `tests/lab/scenarios.sh` in it and removes it. The image has a local test authority (Pebble) and never talks to a public one. Never run it against a real server.

`make lint` runs the checks for Linux only: the program needs systemd, so `PLATFORMS` in `project.mk` and `.github/platforms` name Linux.
