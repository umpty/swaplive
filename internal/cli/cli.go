// Package cli is the command line of swaplive.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/umpty/swaplive/internal/control"
	"github.com/umpty/swaplive/internal/envfile"
	"github.com/umpty/swaplive/internal/hook"
	"github.com/umpty/swaplive/internal/install"
	"github.com/umpty/swaplive/internal/server"
	"github.com/umpty/swaplive/internal/sshcmd"
	"github.com/umpty/swaplive/internal/state"
	"github.com/umpty/swaplive/internal/text"
)

// Exit codes.
const (
	ExitOK      = 0
	ExitFailure = 1
	ExitUsage   = 2
	maxValue    = 8192
)

const usage = "usage: swaplive [--socket PATH] COMMAND ...\n"

const help = usage + `
Commands for the owner of the server, as root:
  install [--key FILE] [--no-https] [--drain SECONDS] [--user NAME] [--root DIR] [--http ADDR] [--https ADDR]
          [--acme-ca URL] [--acme-email ADDRESS] [--acme-root FILE]
  keys add --key FILE (--app NAME | --all)
  uninstall [--yes] [--delete-data]
  apps [list | add APP DOMAIN... | domain APP DOMAIN... | remove APP APP_AGAIN [delete-data]]

Commands that also work over ssh as the deploy user:
  releases APP [--json]
  status APP
  back APP [N] [anyway]
  logs APP [N]
  env APP list | set KEY | unset KEY    (set reads the value from standard input)

Run by the system, not by hand:
  serve [--root DIR]    shell    hook    run

  -h, --help  print this help
  --version   print the version

Exit codes: 0 success, 1 failure, 2 wrong usage

Example: swaplive releases shop
`

// Env is what a command runs in.
type Env struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	Getenv         func(string) string
	Version        string
}

// Errors that callers branch on.
var (
	ErrUsage = errors.New("wrong usage")
	ErrValue = errors.New("the value is not allowed")
	ErrNoApp = errors.New("there is no such app on this server")
	ErrNoGit = errors.New("git is not installed on this server")
)

// Run runs one command line and returns the exit code.
func Run(args []string, env Env) int {
	socket := ""

	if len(args) >= 2 && args[0] == "--socket" {
		socket, args = args[1], args[2:]
	}

	if len(args) == 0 {
		text.Print(env.Stderr, usage)

		return ExitUsage
	}

	code, err := dispatch(args, socket, env)
	if err == nil {
		return code
	}

	text.Printf(env.Stderr, "swaplive: %s\n", text.Clean(err.Error()))

	if errors.Is(err, ErrUsage) {
		text.Print(env.Stderr, usage)
	}

	return max(code, ExitFailure)
}

func dispatch(args []string, socket string, env Env) (int, error) { //nolint:cyclop // one switch over the commands
	switch args[0] {
	case "-h", "--help", "help":
		text.Print(env.Stdout, help)

		return ExitOK, nil
	case "--version", "version":
		text.Printf(env.Stdout, "swaplive %s\n", env.Version)

		return ExitOK, nil
	case "serve":
		return serve(args[1:], env)
	case "shell":
		return shell(args[1:], env)
	case "hook":
		return runHook(args[1:], env)
	case "run":
		return runCommand(args[1:], env)
	case "install":
		return runInstall(args[1:], env)
	case "keys":
		return runKeys(args[1:], env)
	case "uninstall":
		return runUninstall(args[1:], env)
	default:
		return admin(args, socket, env)
	}
}

func newFlags(name string) *flag.FlagSet {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)

	return flags
}

func parse(flags *flag.FlagSet, args []string, positional int) ([]string, error) {
	if err := flags.Parse(args); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUsage, err)
	}

	if positional >= 0 && flags.NArg() != positional {
		return nil, fmt.Errorf("%w: %s takes %d arguments", ErrUsage, flags.Name(), positional)
	}

	return flags.Args(), nil
}

func serve(args []string, env Env) (int, error) {
	flags := newFlags("serve")
	root := flags.String("root", server.DefaultRoot, "")

	if _, err := parse(flags, args, 0); err != nil {
		return ExitUsage, err
	}

	config, err := server.LoadConfig(*root)
	if err != nil {
		return ExitFailure, fmt.Errorf("%w", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	logf := func(format string, args ...any) {
		text.Println(env.Stderr, text.Clean(fmt.Sprintf(format, args...)))
	}

	if err := server.Run(ctx, &config, logf); err != nil {
		return ExitFailure, fmt.Errorf("%w", err)
	}

	return ExitOK, nil
}

func runHook(args []string, env Env) (int, error) {
	flags := newFlags("hook")
	socket := flags.String("socket", server.DefaultSocket, "")
	branch := flags.String("branch", "main", "")

	rest, err := parse(flags, args, 1)
	if err != nil {
		return ExitUsage, err
	}

	options := hook.Options{Socket: *socket, Branch: *branch, App: rest[0]}

	return hook.Run(options, env.Stdin, env.Stdout, env.Stderr, env.Getenv), nil
}

func runCommand(args []string, _ Env) (int, error) {
	flags := newFlags("run")
	file := flags.String("env", "", "")

	rest, err := parse(flags, args, 1)
	if err != nil {
		return ExitUsage, err
	}

	values, err := envfile.Load(*file)
	if err != nil {
		return ExitFailure, fmt.Errorf("%w", err)
	}

	err = syscall.Exec("/bin/sh", []string{"sh", "-c", rest[0]}, envfile.Environ(os.Environ(), values)) //nolint:gosec // the command is the start command of the repository

	return ExitFailure, fmt.Errorf("start: %w", err)
}

type keyFiles []string

func (k *keyFiles) String() string     { return strings.Join(*k, ",") }
func (k *keyFiles) Set(v string) error { *k = append(*k, v); return nil }

func runInstall(args []string, env Env) (int, error) {
	flags := newFlags("install")
	options := install.Options{Out: env.Stdout}

	var keys keyFiles

	flags.StringVar(&options.Root, "root", "", "")
	flags.StringVar(&options.Bin, "program", "", "")
	flags.StringVar(&options.Socket, "socket", "", "")
	flags.StringVar(&options.ShipUser, "user", "", "")
	flags.StringVar(&options.HTTP, "http", "", "")
	flags.StringVar(&options.HTTPS, "https", "", "")
	flags.StringVar(&options.AcmeCA, "acme-ca", "", "")
	flags.StringVar(&options.Email, "acme-email", "", "")
	flags.StringVar(&options.AcmeRoot, "acme-root", "", "")
	flags.BoolVar(&options.NoHTTPS, "no-https", false, "")
	flags.IntVar(&options.Drain, "drain", 0, "")
	flags.Var(&keys, "key", "")

	if _, err := parse(flags, args, 0); err != nil {
		return ExitUsage, err
	}

	for _, path := range keys {
		lines, err := readKeyFile(path, env.Stdin)
		if err != nil {
			return ExitFailure, err
		}

		options.Keys = append(options.Keys, lines...)
	}

	if err := install.Run(context.Background(), &options); err != nil {
		return ExitFailure, fmt.Errorf("%w", err)
	}

	return ExitOK, nil
}

func readKeyFile(path string, stdin io.Reader) ([]string, error) {
	var data []byte

	var err error

	if path == "-" {
		data, err = io.ReadAll(io.LimitReader(stdin, maxValue))
	} else {
		data, err = os.ReadFile(path) //nolint:gosec // the path is built by swaplive from names it checked
	}

	if err != nil {
		return nil, fmt.Errorf("read the key: %w", err)
	}

	var lines []string

	for line := range strings.SplitSeq(string(data), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			lines = append(lines, line)
		}
	}

	return lines, nil
}

func socketOf(socket string, env Env) string {
	if socket != "" {
		return socket
	}

	if value := env.Getenv("SWAPLIVE_SOCKET"); value != "" {
		return value
	}

	return server.DefaultSocket
}

func admin(args []string, socket string, env Env) (int, error) {
	command, err := sshcmd.Parse(strings.Join(args, " "))
	if err != nil || command.Git != "" {
		return ExitUsage, fmt.Errorf("%w: unknown command %q", ErrUsage, clip(args[0]))
	}

	return send(command.Request, socketOf(socket, env), "", env)
}

func clip(s string) string {
	const limit = 40

	return text.Clean(s[:min(len(s), limit)])
}

func send(request control.Request, socket, hint string, env Env) (int, error) { //nolint:gocritic // a record that is read and not changed, a copy is clearer than a pointer
	request.Hint = hint

	if request.Cmd == control.CmdEnv && request.Sub == "set" {
		value, err := readValue(env.Stdin)
		if err != nil {
			return ExitFailure, err
		}

		request.Value = &value
	}

	code, err := control.Call(socket, request, nil, env.Stdout, env.Stderr)
	if err != nil {
		return ExitFailure, fmt.Errorf("%w", err)
	}

	return code, nil
}

func readValue(stdin io.Reader) (string, error) {
	data, err := io.ReadAll(io.LimitReader(stdin, maxValue+1))
	if err != nil {
		return "", fmt.Errorf("read the value: %w", err)
	}

	if len(data) > maxValue {
		return "", fmt.Errorf("%w: it is longer than %d bytes", ErrValue, maxValue)
	}

	value := strings.TrimSuffix(string(data), "\n")

	return strings.TrimSuffix(value, "\r"), nil
}

func shell(args []string, env Env) (int, error) {
	flags := newFlags("shell")
	root := flags.String("root", server.DefaultRoot, "")
	app := flags.String("app", "", "")

	if _, err := parse(flags, args, 0); err != nil {
		return ExitUsage, err
	}

	original := env.Getenv("SSH_ORIGINAL_COMMAND")
	if original == "" {
		text.Printf(env.Stderr, "This account takes git pushes and these commands over ssh:\n%s\n", sshcmd.Usage)

		return ExitUsage, nil
	}

	command, err := sshcmd.Parse(original)
	if err != nil {
		return ExitUsage, fmt.Errorf("%w", err)
	}

	if refused := sshcmd.Allowed(&command, *app); refused != nil {
		return ExitUsage, fmt.Errorf("%w", refused)
	}

	config, err := server.LoadConfig(*root)
	if err != nil {
		return ExitFailure, fmt.Errorf("%w", err)
	}

	if command.Git != "" {
		return receivePack(&config, command.Git, env)
	}

	account := config.ShipUser

	command.Request.Remote = true

	return send(command.Request, config.Socket, control.Hint(account, env.Getenv), env)
}

func receivePack(config *server.Config, app string, env Env) (int, error) {
	repo := state.Open(config.Root, nil).RepoDir(app)
	if _, err := os.Stat(repo); err != nil {
		return ExitFailure, fmt.Errorf("%w: %s. Add it as root with: swaplive apps add %s DOMAIN", ErrNoApp, app, app)
	}

	git, err := lookGit()
	if err != nil {
		return ExitFailure, err
	}

	environ := []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + filepath.Join(config.Root, "ship"), "SSH_CONNECTION=" + env.Getenv("SSH_CONNECTION")}
	err = syscall.Exec(git, []string{"git", "receive-pack", repo}, environ) //nolint:gosec // git and the repository path are ours

	return ExitFailure, fmt.Errorf("start git: %w", err)
}

func lookGit() (string, error) {
	for _, path := range []string{"/usr/bin/git", "/usr/local/bin/git", "/bin/git"} {
		if _, err := os.Stat(path); err == nil {
			return path, nil
		}
	}

	return "", ErrNoGit
}

func runKeys(args []string, env Env) (int, error) {
	if len(args) == 0 || args[0] != "add" {
		return ExitUsage, fmt.Errorf("%w: keys add --key FILE (--app NAME | --all)", ErrUsage)
	}

	flags := newFlags("keys")
	root := flags.String("root", server.DefaultRoot, "")
	app := flags.String("app", "", "")
	all := flags.Bool("all", false, "")

	var files keyFiles

	flags.Var(&files, "key", "")

	if _, err := parse(flags, args[1:], 0); err != nil {
		return ExitUsage, err
	}

	if (*app == "") == !*all || len(files) == 0 {
		return ExitUsage, fmt.Errorf("%w: say --key FILE and either --app NAME for a key of one application or --all for a key that may do everything", ErrUsage)
	}

	var lines []string

	for _, path := range files {
		more, err := readKeyFile(path, env.Stdin)
		if err != nil {
			return ExitFailure, err
		}

		lines = append(lines, more...)
	}

	if err := install.AddKeysTo(*root, lines, *app); err != nil {
		return ExitFailure, fmt.Errorf("%w", err)
	}

	text.Println(env.Stdout, "keys added")

	return ExitOK, nil
}

func runUninstall(args []string, env Env) (int, error) {
	flags := newFlags("uninstall")
	root := flags.String("root", server.DefaultRoot, "")
	yes := flags.Bool("yes", false, "")
	deleteData := flags.Bool("delete-data", false, "")

	if _, err := parse(flags, args, 0); err != nil {
		return ExitUsage, err
	}

	plan, err := install.UninstallPlan(*root, *deleteData)
	if err != nil {
		return ExitFailure, fmt.Errorf("%w", err)
	}

	for _, line := range plan {
		text.Println(env.Stdout, "  "+line)
	}

	if !*yes {
		return ExitFailure, fmt.Errorf("%w: this removes swaplive and its apps as listed. Run it again with --yes to do it", ErrUsage)
	}

	if err := install.Uninstall(context.Background(), *root, *deleteData, env.Stdout); err != nil {
		return ExitFailure, fmt.Errorf("%w", err)
	}

	return ExitOK, nil
}
