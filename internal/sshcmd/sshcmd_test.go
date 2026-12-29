package sshcmd_test

import (
	"errors"
	"testing"

	"github.com/umpty/swaplive/internal/control"
	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/sshcmd"
)

const wordList = "list"

const shopApp = "shop"

const wordApps = "apps"

const wordEnv = "env"

const wordBack = "back"

const wordReleases = "releases"

func TestParseAcceptsTheAllowedWords(t *testing.T) {
	t.Parallel()

	for line, want := range map[string]control.Request{
		"releases shop":                     {Cmd: wordReleases, App: shopApp},
		"releases shop --json":              {Cmd: wordReleases, App: shopApp, JSON: true},
		"back shop":                         {Cmd: wordBack, App: shopApp},
		"back shop 3":                       {Cmd: wordBack, App: shopApp, N: 3},
		"back shop 3 anyway":                {Cmd: wordBack, App: shopApp, N: 3, Anyway: true},
		"back shop anyway":                  {Cmd: wordBack, App: shopApp, Anyway: true},
		"logs shop":                         {Cmd: "logs", App: shopApp},
		"logs shop 50":                      {Cmd: "logs", App: shopApp, N: 50},
		"env shop list":                     {Cmd: wordEnv, App: shopApp, Sub: wordList},
		"env shop set DB_URL":               {Cmd: wordEnv, App: shopApp, Sub: "set", Key: "DB_URL"},
		"env shop unset DB_URL":             {Cmd: wordEnv, App: shopApp, Sub: "unset", Key: "DB_URL"},
		wordApps:                            {Cmd: wordApps, Sub: wordList},
		"apps list":                         {Cmd: wordApps, Sub: wordList},
		"apps add shop a.test b.test":       {Cmd: wordApps, Sub: "add", App: shopApp, Domains: []string{"a.test", "b.test"}},
		"apps remove shop shop delete-data": {Cmd: wordApps, Sub: "remove", App: shopApp, Key: shopApp, Delete: true}, //nolint:dupword // the name is written twice on purpose
		"apps remove shop shop":             {Cmd: wordApps, Sub: "remove", App: shopApp, Key: shopApp},               //nolint:dupword // the name is written twice on purpose
	} {
		command, err := sshcmd.Parse(line)
		if err != nil {
			t.Errorf("%q: %v", line, err)

			continue
		}

		if command.Git != "" || !sameRequest(command.Request, want) {
			t.Errorf("%q = %+v, want %+v", line, command.Request, want)
		}
	}
}

func sameRequest(a, b control.Request) bool { //nolint:gocritic // a record that is read and not changed, a copy is clearer than a pointer
	if len(a.Domains) != len(b.Domains) {
		return false
	}

	for i := range a.Domains {
		if a.Domains[i] != b.Domains[i] {
			return false
		}
	}

	a.Domains, b.Domains = nil, nil

	return a.Cmd == b.Cmd && a.App == b.App && a.Sub == b.Sub && a.Key == b.Key && a.N == b.N && a.Anyway == b.Anyway && a.JSON == b.JSON
}

func TestParseTakesPushes(t *testing.T) {
	t.Parallel()

	for line, app := range map[string]string{
		"git-receive-pack 'shop'":      shopApp,
		"git-receive-pack '/shop.git'": shopApp,
		"git-receive-pack 'shop.git'":  shopApp,
		"git-receive-pack '/shop'":     shopApp,
	} {
		command, err := sshcmd.Parse(line)
		if err != nil || command.Git != app {
			t.Errorf("%q = %+v, %v", line, command, err)
		}
	}
}

func TestParseRefusesEverythingElse(t *testing.T) {
	t.Parallel()

	for _, line := range []string{
		"", "id", wordReleases, "releases shop extra", "releases shop; id", "releases $(id)", "releases `id`", "releases shop | cat",
		"releases shop && id", "releases shop\nid", "releases  shop", "back shop x", "back shop 1 2", "logs shop abc",
		"env shop set", "env shop get X", "env shop set A B", "apps add shop", "apps remove shop", "apps remove shop other extra",
		"git-receive-pack '/etc/passwd'", "git-receive-pack '../shop'", "git-receive-pack 'shop' --x", "git-upload-pack 'shop'",
		"scp -t /tmp", "sftp", "releases ../shop", "releases shop\x00", "back shop 1234567",
	} {
		if _, err := sshcmd.Parse(line); !errors.Is(err, sshcmd.ErrRefused) {
			t.Errorf("%q was not refused: %v", line, err)
		}
	}
}

func TestAKeyOfOneApplicationDoesNothingForAnother(t *testing.T) {
	t.Parallel()

	for line, want := range map[string]bool{
		"releases shop": true, "back shop": true, "git-receive-pack 'shop'": true, "env shop set A": true,
		"releases other": false, "git-receive-pack 'other'": false, "apps": false, "apps list": false, "back other 2": false,
	} {
		command := ignore.Val(sshcmd.Parse(line))
		if got := sshcmd.Allowed(&command, shopApp) == nil; got != want {
			t.Errorf("%q: allowed %v, want %v", line, got, want)
		}

		if sshcmd.Allowed(&command, "") != nil {
			t.Errorf("%q: a key for all was refused", line)
		}
	}

	if command := ignore.Val(sshcmd.Parse("apps domain shop a.test b.test")); command.Request.Sub != "domain" || len(command.Request.Domains) != 2 {
		t.Errorf("domain: %+v", command.Request)
	}
}
