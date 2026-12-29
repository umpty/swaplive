<img src=".github/logo.svg" width="72" height="72" alt="">

# swaplive

Deploy to your own small server with git push, without downtime and with a way back.

Not released yet.

## Install and update

Linux and macOS:

```sh
curl -fsSL https://raw.githubusercontent.com/umpty/install/main/install.sh | sh -s -- swaplive
```

Windows:

```powershell
& ([scriptblock]::Create((irm https://raw.githubusercontent.com/umpty/install/main/install.ps1))) -Name swaplive
```

Run the same command again to update. With Homebrew: `brew install umpty/tap/swaplive` and `brew upgrade`.

## Usage

```sh
swaplive
```

## Development

```sh
make check
```

See [CONTRIBUTING.md](CONTRIBUTING.md).

## License

[MIT](LICENSE)
