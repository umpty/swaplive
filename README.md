<img src=".github/logo.svg" width="72" height="72" alt="">

# swaplive

Deploy to your own small server with git push, without downtime and with a way back.

Not released yet.

```
$ git push live main
remote: receiving 8f2c1e5 as release 14  Add coupons
remote: building 8f2c1e5  (go build -o app .)
remote: built in 6.1 s
remote: started on trial, GET /health 200  0.5 s
remote: switched. 0 requests failed. Back with: ssh ship@203.0.113.7 back shop
$ ssh ship@203.0.113.7 releases shop
*  14  8f2c1e5  now        Add coupons
   13  1b77d0a  2 days     Fix address form
```

One program on the server, no Docker, no forge, no registry. A new version runs next to the old one, has to answer its check three times in a row, and only then gets the traffic. The old one keeps answering until the last request on it is done. A version that does not start, answers 500 or hangs is refused, and the push says why.

## Install and update

On the server, as root, on Linux with systemd (tried on Debian 13):

```sh
curl -fsSL https://raw.githubusercontent.com/umpty/install/main/install.sh | sh -s -- swaplive
swaplive install --key /root/deploy.pub
```

`--key` is a file on the server with the public key (one line) of whoever may push, for instance copied there with `scp ~/.ssh/id_ed25519.pub root@203.0.113.7:/root/deploy.pub`. `install` makes the user `ship`, the directories under `/var/lib/swaplive`, the units `swaplive.socket` and `swaplive.service`, and starts them. It never changes a user, file or unit that it did not make, and says so when one is in its way. Run the same two commands again to update: systemd holds ports 80 and 443 during the restart, so connections wait instead of failing.

## Use

Add an application, as root on the server:

```sh
swaplive apps add shop shop.example.com
```

In the repository of the application, add a file `ship.toml`:

```toml
build = "go build -o app ."
start = "./app"
check = "/health"
```

and push:

```sh
git remote add live ship@203.0.113.7:shop
git push live main
```

`start` has to listen on `127.0.0.1:$PORT`. `check` is a path that answers 2xx when the application is ready. Keys of `ship.toml`:

| Key | Default | Meaning |
|---|---|---|
| `build` | none | Run once per push, as the user of the application, with a memory limit |
| `start` | required | The command that runs the application |
| `check` | `/health` | The path that has to answer 2xx three times in a row |
| `migrate` | none | Run after the build, with the settings. The release is then marked |
| `check_timeout` | 30 | Seconds the new version gets to pass its check |
| `drain` | 30 | Seconds the old version gets to finish its requests, also for websockets |
| `build_timeout` | 600 | Seconds the build may run |
| `build_memory` | `1G` | Memory limit of the build. The running version has none |

The application finds its settings in the environment, a directory that stays across releases in `$DATA_DIR`, and its release number in `$SWAPLIVE_RELEASE`. The build gets no settings.

### Commands

Over ssh as `ship`, and as root on the server without the `ssh ship@host`:

```sh
ssh ship@203.0.113.7 releases shop            # add --json for programs
ssh ship@203.0.113.7 back shop                # the release before the live one
ssh ship@203.0.113.7 back shop 12             # a release by number, also a newer one
ssh ship@203.0.113.7 logs shop 200
printf %s "$SECRET" | ssh ship@203.0.113.7 env shop set DB_PASSWORD
ssh ship@203.0.113.7 env shop list            # names, never values
ssh ship@203.0.113.7 env shop unset DB_PASSWORD
swaplive apps remove shop shop                # the name twice
```

Only these words work over ssh; anything else is refused and no shell is started. Exit codes: 0 success, 1 failure, 2 wrong usage.

### Settings belong to a release

`env set` makes a new release with the same code and the new settings, and puts it live the same way as a push. `back` returns the code and the settings together. One trailing newline of the value is removed. Values may have any characters; they are stored as JSON and never pass through a shell.

### A way back that is careful

- A release with a `migrate` step is marked `migration` in `releases`. Going back past it needs a second word and says which one:

  ```
  $ ssh ship@203.0.113.7 back shop
  release 15 ran a migration step, so the database may not work with release 14. If you are sure, say so with a second word: ssh ship@203.0.113.7 back shop 14 anyway
  ```

- `back` does not depend on the live version: it works when that one is broken. It tries the old release first and refuses when it does not come up.
- When the disk is full, a push is refused ("the disk of the server is full") and `back` still works: it may free a reserve file of 1 MiB that `install` placed for this.
- After a reboot the live release is started again before anything else is done.

### What is checked, and when

- Applications run as a user of their own (`sl-<app>`), with `NoNewPrivileges`, a private `/tmp`, a read only system and write access to their own directories only. One application cannot read the files or settings of another.
- Secrets are never in the repository, in a unit, in the process list or in the output: values of settings are replaced by `***` in build output, in what a failed start wrote and in `logs`. Only the exact value is recognised, and only values of four or more characters.
- Certificates: give `swaplive install` `--https :443`. It gets them from Let's Encrypt for the domains of the apps, keeps them in `/var/lib/swaplive/certs` and redirects plain HTTP to HTTPS. `--acme-ca URL` and `--acme-root FILE` point it at another authority. The tests use a local one (Pebble) only.

## Measured

In a container with 1 CPU and 2 GB (`tests/lab`, Debian 13): 50 pushes in a row under a constant stream of requests with slow answers and one of uploads lost no request (2,727 slow requests and 2,731 uploads). Going back took 0.5 s. The server process used 9 MB after the start and 29 MB after those 50 pushes (the figure of systemd, page cache included). A request through the proxy took 0.65 ms, and 0.30 ms straight to the application, on the loopback of that container.

## What it does not do

Databases, several servers, containers, a web page, building for other platforms, previews. The application and swaplive share one machine; requests to `127.0.0.1` between applications are not blocked. A push that is cut off at the wrong moment can still go live: the commit is then on the server but the branch there may not have moved; `releases` tells the truth.

## Development

```sh
make check
tests/lab/run.sh first back
```

The second one needs Docker and runs the scenarios in a container with systemd. See [CONTRIBUTING.md](CONTRIBUTING.md).

## License

[MIT](LICENSE)
