// Package sshcmd turns what a person typed after ssh into a command, or refuses it. No shell is ever involved.
package sshcmd

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/umpty/swaplive/internal/control"
	"github.com/umpty/swaplive/internal/ignore"
)

const subList = "list"

// Usage lists what is allowed.
const Usage = `releases APP [--json]
status APP
back APP [N] [anyway]
logs APP [N]
env APP list | set KEY | unset KEY
apps [list | add APP DOMAIN... | domain APP DOMAIN... | remove APP APP_AGAIN [delete-data]]
git push to APP`

// ErrRefused is wrapped by every refusal.
var ErrRefused = errors.New("not allowed")

// Command is a parsed line.
type Command struct {
	// Git is the app whose repository receives a push, when the line was a push.
	Git     string
	Request control.Request
}

var (
	pushLine = regexp.MustCompile(`^git-receive-pack '/?([a-z][a-z0-9-]{0,23})(?:\.git)?'$`)
	word     = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	number   = regexp.MustCompile(`^\d{1,6}$`)
)

// Parse reads the original command of an ssh session.
func Parse(line string) (Command, error) {
	if match := pushLine.FindStringSubmatch(line); match != nil {
		return Command{Git: match[1]}, nil
	}

	words := strings.Split(line, " ")
	for _, w := range words {
		if !word.MatchString(w) {
			return Command{}, refuse()
		}
	}

	request, err := request(words)
	if err != nil {
		return Command{}, err
	}

	return Command{Request: request}, nil
}

func refuse() error {
	return fmt.Errorf("%w. These work:\n%s", ErrRefused, Usage)
}

func request(words []string) (control.Request, error) {
	switch words[0] {
	case control.CmdReleases:
		return releases(words[1:])
	case control.CmdBack:
		return back(words[1:])
	case control.CmdStatus:
		return status(words[1:])
	case control.CmdLogs:
		return logs(words[1:])
	case control.CmdEnv:
		return env(words[1:])
	case control.CmdApps:
		return apps(words[1:])
	default:
		return control.Request{}, refuse()
	}
}

func releases(args []string) (control.Request, error) {
	request := control.Request{Cmd: control.CmdReleases}

	if len(args) == 2 && args[1] == "--json" {
		request.JSON = true
		args = args[:1]
	}

	if len(args) != 1 {
		return request, refuse()
	}

	request.App = args[0]

	return request, nil
}

func back(args []string) (control.Request, error) {
	request := control.Request{Cmd: control.CmdBack}

	if n := len(args); n > 0 && args[n-1] == "anyway" {
		request.Anyway = true
		args = args[:n-1]
	}

	if len(args) == 2 && number.MatchString(args[1]) {
		request.N = ignore.Val(strconv.Atoi(args[1]))
		args = args[:1]
	}

	if len(args) != 1 {
		return request, refuse()
	}

	request.App = args[0]

	return request, nil
}

func logs(args []string) (control.Request, error) {
	request := control.Request{Cmd: control.CmdLogs}

	if len(args) == 2 && number.MatchString(args[1]) {
		request.N = ignore.Val(strconv.Atoi(args[1]))
		args = args[:1]
	}

	if len(args) != 1 {
		return request, refuse()
	}

	request.App = args[0]

	return request, nil
}

func env(args []string) (control.Request, error) {
	request := control.Request{Cmd: control.CmdEnv}

	switch {
	case len(args) == 2 && args[1] == subList:
	case len(args) == 3 && (args[1] == "set" || args[1] == "unset"):
		request.Key = args[2]
	default:
		return request, refuse()
	}

	request.App, request.Sub = args[0], args[1]

	return request, nil
}

func apps(args []string) (control.Request, error) { //nolint:cyclop // one case for each form of the command
	request := control.Request{Cmd: control.CmdApps, Sub: subList}

	switch {
	case len(args) == 0 || len(args) == 1 && args[0] == subList:
	case len(args) >= 3 && args[0] == "add":
		request.Sub, request.App, request.Domains = "add", args[1], args[2:]
	case len(args) >= 3 && args[0] == "domain":
		request.Sub, request.App, request.Domains = "domain", args[1], args[2:]
	case len(args) >= minRemove && args[0] == "remove":
		return removal(args)
	default:
		return request, refuse()
	}

	return request, nil
}

const (
	minRemove = 3
	maxRemove = 4
)

func removal(args []string) (control.Request, error) {
	request := control.Request{Cmd: control.CmdApps, Sub: "remove", App: args[1], Key: args[2]}

	switch {
	case len(args) == minRemove:
	case len(args) == maxRemove && args[3] == "delete-data":
		request.Delete = true
	default:
		return request, refuse()
	}

	return request, nil
}

func status(args []string) (control.Request, error) {
	if len(args) != 1 {
		return control.Request{}, refuse()
	}

	return control.Request{Cmd: control.CmdStatus, App: args[0]}, nil
}

// Allowed says whether a key that belongs to one application may run the command. An empty app means a key for all.
func Allowed(command *Command, app string) error {
	if app == "" {
		return nil
	}

	target := command.Git
	if target == "" {
		target = command.Request.App
	}

	if target != app || command.Request.Cmd == control.CmdApps {
		return fmt.Errorf("%w: this key belongs to the application %s only", ErrRefused, app)
	}

	return nil
}
