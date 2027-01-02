# Architecture

## Context

One Linux server with systemd. People reach the applications over HTTP and HTTPS on ports 80 and 443. The owner pushes with `git` over `ssh` and runs commands over `ssh`. swaplive runs as root because it makes users and units; the applications never do.

## Components

```
ssh ship@server -> forced command: swaplive shell ----+
git push -> git receive-pack -> pre-receive hook -----+--> control socket --> server process
                                                                              |-- deploy engine -> runner (systemd) -> unit per release
                                                                              |-- proxy -> 127.0.0.1:port of the live release
                                                                              +-- state on disk
```

| Package | Responsible for |
|---|---|
| `cli` | Arguments, exit codes, the forced command, the admin commands |
| `sshcmd` | The list of allowed words, refusing everything else |
| `hook` | Sends the pushed commit to the server and relays its answer |
| `control` | The protocol on the socket, the server, the client |
| `deploy` | Build, trial, switch, back, settings, apps, recovery, reviving a lost release |
| `runner` | What the system does: units, users, logs (systemd, and a plain one for tests) |
| `proxy` | Routes by host name, switches in one step, counts what is still running |
| `state` | Apps, releases, settings, atomic writes, the reserve for a full disk |
| `server` | Sockets, certificates, graceful stop |
| `install` | Users, directories, units, keys, the program |
| `ship`, `text`, `envfile`, `ignore` | `ship.toml`, safe output, settings of a release, deliberate ignoring |

Dependencies point inward: `deploy` knows `runner` through an interface and `proxy` and `state` directly; nothing below `cli` knows about the command line.

## Data

Everything lives below `/var/lib/swaplive` (mode 0711, root).

| Path | Content |
|---|---|
| `config.json` | What `install` was told: ship user, ports, certificate authority |
| `apps/<app>/app.json` | The app: user, domains, branch, next release number, the live instance. Written atomically (temporary file, sync, rename, sync of the directory) |
| `apps/<app>/settings.json` | Current settings, root only (0600) |
| `apps/<app>/seen.json` | Every value that was ever a setting, root only (0600), so that `logs` and push output can hide them |
| `apps/<app>/releases/<n>/` | `meta.json`, `env.json` (the settings of that release, readable by the app user only), `src/` |
| `apps/<app>/data`, `home` | Kept across releases, owned by the app user |
| `repos/<app>.git` | The bare repository that receives pushes |
| `certs/` | Certificates and account keys from CertMagic |
| `reserve` | A file of 1 MiB that only `back` may free when the disk is full |

Every directory and file swaplive made carries a marker (`.swaplive`, or `# placed by swaplive` in hooks and units), and nothing without the marker is changed or removed.

## Flows

Push: the hook sends `git archive` of the pushed commit over the control socket in frames. The server unpacks it into a new release directory with `os.Root`, runs the build as the app user in a transient unit with a memory limit, runs the migration step if there is one (and marks the release), starts the new release on a free port next to the old one, asks `GET <check>` until it has answered 2xx three times, each time making sure that the socket that listens on the port belongs to a process of the unit, tells the hook it is ready and waits for its go, writes `app.json` (the commit point; before it, the hook looks whether the ssh connection of the pusher still exists, and no go is given when it is gone), switches the proxy in one step and drains the old release in the background. Any failure before the commit point stops the units and removes the release directory.

Back: the same from "start", for an old release that is still on disk. The write of `app.json` may free the reserve when the disk is full.

An application that stops is started again by systemd (`Restart=always`) and by a loop in the server that tries again with growing pauses (5 s up to 5 minutes) and keeps the proxy from sending visitors to a dead port. Start of the server: it attaches the proxy to the units that run, then removes what an interrupted change left (releases that were never finished, units that belong to no release) and starts the live release again when its unit is gone, as after a reboot.

## Threats

Assets: the settings and secrets of each app, the machine, the availability of the apps.

| Threat | Defence |
|---|---|
| A broken version goes live | Trial and a streak of good answers before the switch; the old one keeps serving |
| One app reads another | Users of their own, directories 0700, settings readable by the owner of the release only, `NoNewPrivileges`, private `/tmp` |
| A push runs as root or reaches the socket | Builds run as the app user; the socket is not readable by app users |
| A secret in output | All output goes through one filter that hides the values of settings and writes control characters as escapes; values are not accepted on the command line |
| A hostile archive | See the entry points in the brief |
| A hostile ssh command | A list of words, no shell |
| Overwriting what is not ours | Marker checks before every overwrite and removal |

Left out on purpose: a hostile deploy user (every key that may push can also run `apps`, `env` and `back`), network access between apps on 127.0.0.1, and secrets that an application prints in a form other than the exact value.

## Constraints

The lab is Debian 13 with systemd 257. Other systems with transient units and `ProtectSystem` should work but were not tried. The lab container had 1 CPU and 2 GB, and the server process used 9 MB after the start and 29 MB after 50 pushes under load. The build gets `MemoryMax` (default 1G, `build_memory` in `ship.toml`), the running release gets no limit.
