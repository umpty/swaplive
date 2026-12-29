# Brief

| Field | Value |
|---|---|
| Size | application |
| Blueprint | service, cli |
| Stack | go |
| Owner | ssl |

## Problem

Anyone who runs a few web applications on one small Linux server and wants to deploy with `git push` has three choices today, and each fails somewhere. Dokku and Kamal need Docker. piku has no Docker but does not say what happens to requests during a switch, and has no command to go back. motel needs a forge and a CI that builds archives. A push that breaks the application, a deploy that drops requests, and a way back that makes things worse are the three faults people fear most.

## Users

Developers with one server of their own (a VPS of a few euros a month) running one to ten applications, who know `git` and `ssh` and do not want Docker, a forge or a registry.

## Prior art

| Tool | Used or read | Gets right | Gets wrong | We take |
|---|---|---|---|---|
| Dokku 0.38 | read | Real `git push`, checks before the switch, complete | Needs Docker. No list of releases and no way back (issue 8938) | Checks before the switch |
| Kamal 2.13 | read | Switch without downtime, keeps old versions, can go back | Docker and a registry, not by `git push`. Going back is hard to understand (issue 1658) | Old versions stay, going back is one command |
| piku 1.0 | tried (push, build and nginx file worked in a container; its uwsgi workers did not start there and were not fixed, so its behaviour under load was not measured) | Real `git push`, tiny, no Docker | The manual says nothing about switching without downtime or going back | The shape: a Git remote on the server itself |
| motel 0.9 | read | No Docker, one program with Caddy, keeps releases | The push goes to a forge and its CI builds an archive. Debian 13 only | Releases kept, switch after a check |
| uncloud, Sidekick, Coolify, Dokploy | read | Several machines, or a web page | Docker, more to run | Nothing |

## What makes this one worth using

`git push` to the server itself is enough: no forge, no CI, no registry, no containers. The old version keeps answering until the new one has proven itself with requests, and going back is one command that also works when the new version is broken, the disk is full or the server was restarted halfway. Both are measured in `tests/lab`.

## Stack

Go: a long running network service with a proxy in it (`go.md`, `stack.md` step 3). The standard library proxies HTTP. CertMagic (the library under Caddy) gets and renews certificates. systemd runs the applications as transient units, each as a user of its own. Docker was ruled out by the task.

## Scope

- `git push` to `ship@server:app`: build on the server, start the new version next to the old one, check it, switch, drain the old one.
- `releases`, `back`, `logs`, `env` and `apps` over ssh, and the same on the server as root.
- Settings and secrets per application and per release.
- Certificates from Let's Encrypt or another ACME authority, kept across restarts.

## Non goals

Databases, several servers, containers, a web page, building for other platforms, previews, running as anything but systemd on Linux.

## Updates

`swaplive install` is also the update: run the newer program with the same command and it replaces `/usr/local/bin/swaplive` and restarts the service. systemd holds the listening sockets, so connections wait instead of being refused. What is stored (`/var/lib/swaplive`): see `docs/architecture.md`. The state files carry no version number yet; a change of format will add one.

## Budgets

| Budget | Target | Measured by |
|---|---|---|
| Requests lost over 50 pushes under load | 0 | `tests/lab/run.sh first fifty` |
| Going back | under 2 s | `tests/lab/run.sh first timing` |
| Memory of the server process at rest | under 40 MB | `tests/lab/run.sh first timing` |

## Entry points

| Entry | Defended against |
|---|---|
| `ssh` with a key that has a forced command | Anything but the words listed in `swaplive --help`: no shell is ever started, every word is checked against a pattern |
| The control socket `/run/swaplive/control.sock` | Reachable by root and the group of the deploy user only. Header and frame sizes are limited, a request that is cut off changes nothing |
| The pushed commit | Archive entries other than files, directories and links, paths that leave the directory, links that are followed to write elsewhere (the directory is opened with `os.Root`), more than 200,000 entries, more than 4 GiB |
| `ship.toml` | Unknown keys, control characters, lengths, ranges |
| HTTP and HTTPS on the public ports | Header size and time limits, a host name that no app has, a certificate for names that no app has |
| The applications themselves | Run as users of their own with `NoNewPrivileges`, a private `/tmp`, `ProtectSystem=strict` and write access to their own directories only |

## Deviations

The blueprints ask for an OpenAPI document and a container image. The control protocol is internal and only spoken by the same program, so it has no OpenAPI document, and the program is its own install: there is no image because the task is to deploy without Docker.

## Done

- `make check` passes, and `tests/lab/run.sh` passes every scenario in a container with systemd.
- The faults in the idea file each have a scenario that fails when the protection is removed.
- The README was followed in a clean container.
