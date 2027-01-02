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
remote: switched. 0 requests failed so far. Back with: ssh ship@203.0.113.7 back shop
$ ssh ship@203.0.113.7 releases shop
*  14  8f2c1e5  now        Add coupons
   13  1b77d0a  2 days     Fix address form
```

One program on the server, no Docker, no forge, no registry. A new version runs next to the old one, has to answer its check three times in a row, and only then gets the traffic. The old one keeps answering until the last request on it is done, for at most `drain` seconds (30 unless you set it): after that a running download or WebSocket on the old version is cut. "Failed so far" is counted at the switch, not after the drain; the journal records what was cut. A version that does not start, answers 500 or hangs is refused, and the push says why.

## Install and update

On the server, as root, on Linux with systemd 254 or later. `git` has to be installed, and so do the languages and tools your applications build and run with (node, python3 and so on): swaplive does not bring them.

```sh
curl -fsSL https://raw.githubusercontent.com/umpty/install/main/install.sh | sh -s -- swaplive
swaplive install --key /root/deploy.pub
```

`--key` is a file on the server with the public key (one line) of whoever may push, for instance copied there with `scp ~/.ssh/id_ed25519.pub root@203.0.113.7:/root/deploy.pub`. `install` makes the user `ship`, the directories under `/var/lib/swaplive`, the units `swaplive.socket` and `swaplive.service`, and starts them. It never changes a user, file or unit that it did not make, and says so when one is in its way. If another program already holds port 80 or 443, `install` changes nothing, names that program and stops. Either run swaplive behind it (`--http 127.0.0.1:8080`, and let that server pass the sites to that address) or stop the other program yourself. Behind another web server an application is told `http` and the address of that server, not that of the visitor, so one that insists on https redirects in circles there.

Run `swaplive install --key ...` again to update. Everything chosen before (ports, certificate authority, user) is kept; `--no-https` turns https off. The new process takes over the open sockets of the old one, so a new visitor is answered by the new process at once. An update that comes while a push is running waits for it, and pushes are refused for that moment. If the new program does not come up, the old one goes on. The old process only finishes the connections that are running, for at most 30 seconds (`--drain SECONDS` sets it): after that a download or WebSocket on it is cut.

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

`start` has to listen on `127.0.0.1:$PORT` itself (in the process it starts or a child of it): an answer from any other program on that port does not count. `check` is a path that answers 2xx when the application is ready. It is asked with the host name `127.0.0.1`, so an application with a list of allowed hosts has to allow that name. Keys of `ship.toml`:

| Key | Default | Meaning |
|---|---|---|
| `build` | none | Run once per push, as the user of the application, with a memory limit |
| `start` | required | The command that runs the application |
| `check` | `/health` | The path that has to answer 2xx three times in a row |
| `migrate` | none | Run after the build, with the settings. The release is then marked |
| `check_timeout` | 30 | Seconds the new version gets to pass its check |
| `drain` | 30 | The longest time in seconds that the old version gets to finish its requests, downloads, uploads and websockets. New visitors never wait for it |
| `build_timeout` | 600 | Seconds the build may run |
| `build_memory` | `1G` | Memory limit of the build. The running version has none |
| `build_env` | none | Names of settings that the build may see, as in `["NPM_TOKEN"]`. It sees no other |
| `keep` | 5 | How many finished releases stay on disk. Every `env set` makes one |

The application finds its settings in the environment, a directory that stays across releases in `$DATA_DIR`, and its release number in `$SWAPLIVE_RELEASE`. Write files that have to survive to `$DATA_DIR`: the directory with the code is new for every release, so a database or counter next to the code starts again after the next push. The `start` command runs through `sh -c`, so `$NAME` and `${NAME}` in it are expanded by the shell, with the settings. The build gets no settings except those named in `build_env`: the settings of a release are written after the build, and the build cannot see those of other releases, `settings.json` or `$DATA_DIR`.

An application that stops or is lost is started again, with growing pauses; `releases` and `apps` say "not running" while it is down, and visitors get a 503 meanwhile. When it does not come back, `back APP N` with the live number starts it again.

The newest `keep` releases are kept (five unless `ship.toml` says another number).

### Commands

Over ssh as `ship`, and as root on the server without the `ssh ship@host`:

```sh
ssh ship@203.0.113.7 releases shop            # add --json for programs
ssh ship@203.0.113.7 status shop              # what is live, and whether the last push was seen to its end
ssh ship@203.0.113.7 back shop                # the release before the live one
ssh ship@203.0.113.7 back shop 12             # a release by number, also a newer one
ssh ship@203.0.113.7 logs shop 200
printf %s "$SECRET" | ssh ship@203.0.113.7 env shop set DB_PASSWORD
ssh ship@203.0.113.7 env shop list            # names, never values
ssh ship@203.0.113.7 env shop unset DB_PASSWORD
swaplive apps domain shop shop.example.com www.shop.example.com   # change the names, no restart
swaplive keys add --key /root/other.pub --app shop   # a key that belongs to one application
swaplive keys add --key /root/other.pub --all        # a key that may do everything
swaplive uninstall --yes                      # without --yes it lists what it would remove
swaplive apps remove shop shop                # the name twice; a copy of the data stays in /var/lib/swaplive/removed
swaplive apps remove shop shop delete-data    # and the data with it
```

Only these words work over ssh; anything else is refused and no shell is started. The key that `install` was given may run all of these; a key added with `keys add --app NAME` runs them for that application only. Removing an application removes its keys. To change what a key may do, take its line out of `/var/lib/swaplive/ship/.ssh/authorized_keys` and add it again. Adding and removing apps (`swaplive apps add`, `apps remove`) is done as root on the server only. Exit codes: 0 success, 1 failure, 2 wrong usage.

### Settings belong to a release

`env set` makes a new release with the same code and the new settings, and puts it live the same way as a push. `back` returns the code and the settings together, and the settings of the release you went back to are the settings of the next push: nothing that was rolled back returns by itself. `logs` hides every value that was a setting at any time. One trailing newline of the value is removed. Values may have any characters; they are stored as JSON and never pass through a shell.

### A way back that is careful

- A release with a `migrate` step is marked `migration` in `releases`, also when that push was refused afterwards: the step did run. Going back past it needs a second word and says which one. Going back does not bring data back, only code and settings. An application that migrates by itself when it starts is not marked:

  ```
  $ ssh ship@203.0.113.7 back shop
  release 15 ran a migration step, so the database may not work with release 14, and the data does not go back with the code. If you are sure, say so with a second word: ssh ship@203.0.113.7 back shop 14 anyway
  ```

- `back` does not depend on the live version: it works when that one is broken. It tries the old release first and refuses when it does not come up.
- When the disk is full, a push is refused, the old version keeps serving and `back` still works: it may free a reserve file of 1 MiB that `install` placed for this.
- After a reboot the live release is started again before anything else is done.

### What is checked, and when

- Applications run as a user of their own (`sl-<app>`), with `NoNewPrivileges`, a private `/tmp`, a read only system and write access to their own directories only. One application cannot read the files or settings of another.
- Secrets are never in the repository, in a unit, in the process list or in the output: values of settings are replaced by `***` in build output, in what a failed start wrote and in `logs`. Only the exact value is recognised, and only values of four or more characters.
- Certificates: give `swaplive install` `--https :443`. It gets them from Let's Encrypt for the domains of the apps, keeps them in `/var/lib/swaplive/certs` and redirects plain HTTP to HTTPS, but only for a name that has a certificate. A name gets its certificate as soon as it is added, without waiting for a visitor. `swaplive apps` shows for each name whether the certificate is ok or failing, and why. After a failure the authority is not asked again for that name for 15 minutes, then 30, doubling up to a day; the pause survives a restart. `--acme-ca URL` and `--acme-root FILE` point it at another authority.

## Resources

The server process needs about 30 MB of memory, and the proxy adds under a millisecond to a request.

## What it does not do

Databases, several servers, containers, a web page, building for other platforms, previews. The application and swaplive share one machine; requests to `127.0.0.1` between applications are not blocked. A push whose connection is cut is not switched: just before the switch the hook looks whether the person who pushed is still there. If the cut comes in the last moments it can still go live; `releases` tells the truth. `releases` and `status` say when a push that went live was not seen to its end by the person who made it, and the next push says it too. `swaplive uninstall --yes` removes what swaplive placed (units, users, `/var/lib/swaplive`, the program) and keeps the data of the apps in `swaplive-kept-<time>` next to it unless `--delete-data` is given. A file, directory or user that swaplive did not make stays, and it says so.

## Development

```sh
make check
```

See [CONTRIBUTING.md](CONTRIBUTING.md).

## License

[MIT](LICENSE)
