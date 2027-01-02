package install_test

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/install"
	"github.com/umpty/swaplive/internal/server"
	"github.com/umpty/swaplive/internal/state"
)

const (
	shipName = "ship"
	shopName = "shop"
)

const key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dutJzQVa5 me@laptop"

func TestParseKeyTakesPlainPublicKeysOnly(t *testing.T) {
	t.Parallel()

	parsed, err := install.ParseKey(key)
	if err != nil || parsed.Type != "ssh-ed25519" || parsed.Blob == "" || parsed.Comment != "me@laptop" {
		t.Errorf("ParseKey = %+v %v", parsed, err)
	}

	if odd := ignore.Val(install.ParseKey("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dutJzQVa5 a b\"c$(x)")); odd.Comment != "a-b_c__x_" {
		t.Errorf("comment = %q", odd.Comment)
	}

	for _, line := range []string{
		"", "ssh-ed25519", `command="id" ssh-ed25519 AAAA x`, "from=\"1.1.1.1\" ssh-ed25519 AAAA", "ssh-dss AAAA x", "ssh-ed25519 not*base64 x", "random words here",
	} {
		if _, err := install.ParseKey(line); !errors.Is(err, install.ErrInstall) {
			t.Errorf("%q was accepted", line)
		}
	}
}

func TestInstallNeedsRootAndSystemd(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("this one is about an ordinary user")
	}

	err := install.Run(context.Background(), &install.Options{Out: os.Stderr})
	if !errors.Is(err, install.ErrInstall) {
		t.Errorf("error = %v", err)
	}
}

func TestValidateRefusesOddPathsUsersAndAddresses(t *testing.T) {
	t.Parallel()

	good := install.Options{}
	good.Defaults()

	if err := good.Validate(); err != nil {
		t.Fatalf("defaults: %v", err)
	}

	for name, change := range map[string]func(*install.Options){
		"relative root":   func(o *install.Options) { o.Root = "var/lib" },
		"space in root":   func(o *install.Options) { o.Root = "/var/lib/my swaplive" },
		"quote in bin":    func(o *install.Options) { o.Bin = "/usr/local/bin/swap'live" },
		"dots":            func(o *install.Options) { o.Socket = "/run/../etc/x" },
		"user with space": func(o *install.Options) { o.ShipUser = "ship it" },
		"user uppercase":  func(o *install.Options) { o.ShipUser = "Ship" },
		"address":         func(o *install.Options) { o.HTTP = "eighty" },
		"https address":   func(o *install.Options) { o.HTTPS = "443;id" },
	} {
		options := good
		change(&options)

		if err := options.Validate(); !errors.Is(err, install.ErrInstall) {
			t.Errorf("%s was accepted", name)
		}
	}
}

func options(t *testing.T) install.Options {
	t.Helper()

	dir := t.TempDir()
	o := install.Options{UnitDir: filepath.Join(dir, "units"), Keys: []string{key}}
	o.Root, o.Bin, o.Socket, o.ShipUser, o.HTTP, o.HTTPS = filepath.Join(dir, "root"), filepath.Join(dir, "bin"), "/run/swaplive/control.sock", shipName, ":80", ":443"
	o.Out = os.Stderr

	if err := os.Mkdir(o.UnitDir, 0o755); err != nil { //nolint:gosec // a test that makes its own files in its own directory
		t.Fatal(err)
	}

	return o
}

func TestUnitsHoldTheSocketsAndTheGroup(t *testing.T) {
	t.Parallel()

	o := options(t)
	socket := install.SocketUnitText(&o)

	for _, want := range []string{"ListenStream=80\n", "ListenStream=443\n", "ListenStream=/run/swaplive/control.sock\n", "SocketGroup=ship", "SocketMode=0660", "DirectoryMode=0755"} {
		if !strings.Contains(socket, want) {
			t.Errorf("socket unit lacks %q:\n%s", want, socket)
		}
	}

	service := install.ServiceUnitText(&o)
	if !strings.Contains(service, "Requires=swaplive.socket") || !strings.Contains(service, "ExecStart="+o.Bin+" serve --root "+o.Root) || !strings.Contains(service, "WantedBy=multi-user.target") {
		t.Errorf("service unit:\n%s", service)
	}

	o.HTTP, o.HTTPS = "127.0.0.1:8080", ""
	if got := install.SocketUnitText(&o); !strings.Contains(got, "ListenStream=127.0.0.1:8080\n") || strings.Contains(got, "443") {
		t.Errorf("socket unit for a local address:\n%s", got)
	}
}

func TestUnitsAreOnlyWrittenOverTheirOwn(t *testing.T) {
	t.Parallel()

	o := options(t)

	changed, err := install.WriteBothUnits(&o)
	if err != nil || !changed {
		t.Fatalf("first write: %v %v", changed, err)
	}

	if changed, err := install.WriteBothUnits(&o); err != nil || changed {
		t.Errorf("second write of the same units: %v %v", changed, err)
	}

	o.HTTPS = ""
	if changed, err := install.WriteBothUnits(&o); err != nil || !changed {
		t.Errorf("a changed socket is written again: %v %v", changed, err)
	}

	foreign := filepath.Join(o.UnitDir, "swaplive.service")
	if err := os.WriteFile(foreign, []byte("[Service]\nExecStart=/bin/other\n"), 0o644); err != nil { //nolint:gosec // a test that makes its own files in its own directory
		t.Fatal(err)
	}

	if _, err := install.WriteBothUnits(&o); !errors.Is(err, install.ErrInstall) {
		t.Errorf("a unit that is not ours was overwritten: %v", err)
	}

	if data := ignore.Val(os.ReadFile(foreign)); !strings.Contains(string(data), "/bin/other") { //nolint:gosec // a test that reads its own files
		t.Errorf("the foreign unit changed: %q", data)
	}
}

func TestKeysAreAddedOnceAndOnlyToOurOwnFile(t *testing.T) {
	t.Parallel()

	o := options(t)

	if err := install.AddKeysFor(&o, os.Getuid(), os.Getgid()); err != nil {
		t.Fatalf("AddKeys: %v", err)
	}

	if err := install.AddKeysFor(&o, os.Getuid(), os.Getgid()); err != nil {
		t.Fatalf("AddKeys again: %v", err)
	}

	path := filepath.Join(o.Root, shipName, ".ssh", "authorized_keys")

	data, err := os.ReadFile(path) //nolint:gosec // the path is built by swaplive from names it checked
	if err != nil || strings.Count(string(data), "ssh-ed25519") != 1 {
		t.Fatalf("authorized_keys: %v\n%s", err, data)
	}

	if !strings.Contains(string(data), `command="`+o.Bin+" shell --root "+o.Root+`",restrict ssh-ed25519`) {
		t.Errorf("the key is not tied to the shell command:\n%s", data)
	}

	if info := ignore.Val(os.Stat(path)); info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v", info.Mode())
	}

	o.Keys = []string{`ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dutJzQVa6 second`}
	if err := install.AddKeysFor(&o, os.Getuid(), os.Getgid()); err != nil {
		t.Fatalf("second key: %v", err)
	}

	if data := ignore.Val(os.ReadFile(path)); strings.Count(string(data), "ssh-ed25519") != 2 { //nolint:gosec // a test that reads its own files
		t.Errorf("the second key was not added next to the first:\n%s", data)
	}

	o.Keys = []string{`command="id" ssh-ed25519 AAAA x`}
	if err := install.AddKeysFor(&o, os.Getuid(), os.Getgid()); !errors.Is(err, install.ErrInstall) {
		t.Errorf("a key with options was accepted: %v", err)
	}
}

func TestAuthorizedKeysThatAreNotOursStayAndNoKeyIsRefused(t *testing.T) {
	t.Parallel()

	o := options(t)
	dir := filepath.Join(o.Root, shipName, ".ssh")

	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	mine := filepath.Join(dir, "authorized_keys")
	if err := os.WriteFile(mine, []byte("ssh-ed25519 AAAA somebody\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := install.AddKeysFor(&o, os.Getuid(), os.Getgid()); !errors.Is(err, install.ErrInstall) {
		t.Errorf("a file that is not ours was taken over: %v", err)
	}

	if data := ignore.Val(os.ReadFile(mine)); string(data) != "ssh-ed25519 AAAA somebody\n" { //nolint:gosec // a test that reads its own files
		t.Errorf("the file changed: %q", data)
	}

	empty := options(t)
	empty.Keys = nil

	if err := install.AddKeysFor(&empty, os.Getuid(), os.Getgid()); err == nil || !strings.Contains(err.Error(), "no public key") {
		t.Errorf("an install without any key: %v", err)
	}
}

func TestRootAndProgramAreOnlyClaimedWhenEmptyOrOurs(t *testing.T) { //nolint:cyclop // a test that walks one flow step by step
	t.Parallel()

	o := options(t)
	if err := install.ClaimRootFor(&o); err != nil {
		t.Errorf("a root that does not exist: %v", err)
	}

	if err := install.LayoutFor(&o); err != nil {
		t.Fatalf("Layout: %v", err)
	}

	if err := install.ClaimRootFor(&o); !errors.Is(err, install.ErrInstall) {
		t.Errorf("a directory that is not ours was claimed: %v", err)
	}

	if err := install.SaveConfigFor(&o); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	if err := install.ClaimRootFor(&o); err != nil {
		t.Errorf("our own root: %v", err)
	}

	other := o
	other.ShipUser = "somebody"

	if err := install.ClaimRootFor(&other); !errors.Is(err, install.ErrInstall) {
		t.Errorf("another ship user on the same root: %v", err)
	}

	if err := install.PlaceProgramFor(&o); err != nil {
		t.Fatalf("PlaceProgram: %v", err)
	}

	foreign := options(t)
	if err := os.WriteFile(foreign.Bin, []byte("#!/bin/sh\necho something else\n"), 0o755); err != nil { //nolint:gosec // a test that makes its own files in its own directory
		t.Fatal(err)
	}

	if err := install.PlaceProgramFor(&foreign); !errors.Is(err, install.ErrInstall) {
		t.Errorf("a program that is not swaplive was replaced: %v", err)
	}

	if data := ignore.Val(os.ReadFile(foreign.Bin)); !strings.Contains(string(data), "something else") {
		t.Errorf("the foreign program changed: %q", data)
	}

	link := options(t)
	if err := os.Symlink("/bin/sh", link.Bin); err != nil {
		t.Fatal(err)
	}

	if err := install.PlaceProgramFor(&link); !errors.Is(err, install.ErrInstall) {
		t.Errorf("a link was replaced: %v", err)
	}
}

func TestAnUpdateKeepsEverythingThatWasChosen(t *testing.T) { //nolint:cyclop // a test that walks one flow step by step
	t.Parallel()

	chosen := options(t)
	chosen.HTTP, chosen.HTTPS, chosen.ShipUser = "127.0.0.1:8080", ":8443", "deploy"
	chosen.AcmeCA, chosen.Email, chosen.AcmeRoot = "https://ca.example/dir", "me@example.test", "/etc/ca.pem"

	if err := install.SaveConfigFor(&chosen); err != nil {
		t.Fatal(err)
	}

	before := install.SocketUnitText(&chosen)

	update := install.Options{
		Keys: []string{key},
		Root: chosen.Root,
	}

	old, err := server.LoadConfig(chosen.Root)
	if err != nil {
		t.Fatal(err)
	}

	update.Inherit(&old)
	update.Defaults()
	update.UnitDir = chosen.UnitDir

	if update.HTTP != chosen.HTTP || update.HTTPS != chosen.HTTPS || update.ShipUser != "deploy" || update.AcmeCA != chosen.AcmeCA || update.Email != chosen.Email || update.AcmeRoot != chosen.AcmeRoot || update.Bin != chosen.Bin || update.Socket != chosen.Socket {
		t.Fatalf("the update forgot what was chosen: %+v", update.Config)
	}

	if got := install.SocketUnitText(&update); got != before {
		t.Errorf("the update changes the sockets:\n%s\nagainst\n%s", got, before)
	}

	off := install.Options{NoHTTPS: true}
	off.Inherit(&old)

	if off.HTTPS != "" {
		t.Errorf("--no-https did not turn https off: %q", off.HTTPS)
	}
}

func TestAPortThatAnotherProgramHoldsStopsTheInstallation(t *testing.T) {
	t.Parallel()

	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { ignore.Err(listener.Close()) })

	o := options(t)
	o.HTTP, o.HTTPS = listener.Addr().String(), ""

	err = install.CheckPortsFor(&o, nil, func(string) string { return "nginx" })
	if !errors.Is(err, install.ErrInstall) || !strings.Contains(err.Error(), "nginx") || !strings.Contains(err.Error(), "--http 127.0.0.1:8080") {
		t.Fatalf("error = %v", err)
	}

	if err := install.CheckPortsFor(&o, []string{o.HTTP}, func(string) string { return "" }); err != nil {
		t.Errorf("a port that swaplive holds itself was refused: %v", err)
	}

	if got := install.HolderOf(`LISTEN 0 511 0.0.0.0:80 0.0.0.0:* users:(("nginx",pid=412,fd=6),("nginx",pid=413,fd=6))`); got != "nginx" {
		t.Errorf("holder = %q", got)
	}
}

func TestKeysAreCheckedBeforeAnythingIsChanged(t *testing.T) {
	t.Parallel()

	o := options(t)
	o.Keys = nil

	if err := install.PreCheckFor(&o); !errors.Is(err, install.ErrInstall) || !strings.Contains(err.Error(), "no public key") {
		t.Errorf("no key: %v", err)
	}

	if _, err := os.Stat(o.Root); err == nil {
		t.Error("the check made something")
	}

	o.Keys = []string{key}
	if err := install.PreCheckFor(&o); err != nil {
		t.Errorf("a good key: %v", err)
	}

	o.Keys = []string{"not a key"}
	if err := install.PreCheckFor(&o); err == nil {
		t.Error("a bad key was accepted")
	}
}

func TestSmallHelpersOfTheInstallation(t *testing.T) {
	t.Parallel()

	if err := install.ExecuteFor("true"); err != nil {
		t.Errorf("true: %v", err)
	}

	if err := install.ExecuteFor("false"); err == nil {
		t.Error("a command that fails was taken for done")
	}

	if install.HostnameOf() == "" {
		t.Error("no host name")
	}

	if install.PortHolderOf("not an address") != "" || install.PortHolderOf("127.0.0.1:1") != "" {
		t.Error("a holder was named for a port nobody holds")
	}

	if install.CanHandOverNow() || install.ActiveSocketNow() {
		t.Skip("swaplive runs on this machine")
	}
}

func TestAKeyOfOneApplicationNamesItInItsLine(t *testing.T) {
	t.Parallel()

	o := options(t)
	parsed := ignore.Val(install.ParseKey(key))

	if line := install.KeyLine(&o, parsed); strings.Contains(line, "--app") {
		t.Errorf("a key for all names an app: %s", line)
	}

	o.KeyApp = shopName
	if line := install.KeyLine(&o, parsed); !strings.Contains(line, "shell --root "+o.Root+" --app shop\",restrict ssh-ed25519") {
		t.Errorf("line = %s", line)
	}

	if err := install.AddKeysTo(t.TempDir(), []string{key}, shopName); err == nil {
		t.Error("keys were added to a root that is not an installation")
	}
}

func TestRemovingSwaplivePlansWhatItRemovesAndKeeps(t *testing.T) {
	t.Parallel()

	o := options(t)
	ignore.Err(install.LayoutFor(&o))
	ignore.Err(install.SaveConfigFor(&o))
	store := state.Open(o.Root, nil)
	ignore.Err(store.AddApp(&state.App{Name: shopName, User: "sl-shop", UID: -1, GID: -1}))

	plan := strings.Join(ignore.Val(install.UninstallPlan(o.Root, false)), "\n")
	for _, want := range []string{"stop shop and remove its user sl-shop", "remove the user ship", "is kept in a directory"} {
		if !strings.Contains(plan, want) {
			t.Errorf("plan lacks %q:\n%s", want, plan)
		}
	}

	if plan := strings.Join(ignore.Val(install.UninstallPlan(o.Root, true)), "\n"); !strings.Contains(plan, "DELETED") {
		t.Errorf("deleting is not said:\n%s", plan)
	}

	if _, err := install.UninstallPlan(t.TempDir(), false); err == nil {
		t.Error("a plan for a root that is not an installation")
	}
}

func TestTheDataOfAnAppIsMovedAndNothingIsSaidOfAnAppWithoutData(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	data := filepath.Join(dir, "data")

	if err := os.MkdirAll(data, 0o750); err != nil {
		t.Fatal(err)
	}

	ignore.Err(os.WriteFile(filepath.Join(data, "customers.db"), []byte("rows"), 0o600))

	if err := install.MoveData(data, filepath.Join(dir, "kept", shopName)); err != nil {
		t.Fatal(err)
	}

	if got := ignore.Val(os.ReadFile(filepath.Join(dir, "kept", shopName, "customers.db"))); string(got) != "rows" { //nolint:gosec // a test that reads its own files
		t.Errorf("kept = %q", got)
	}

	if err := install.MoveData(filepath.Join(dir, "none"), filepath.Join(dir, "kept", "other")); err != nil {
		t.Errorf("an app without data: %v", err)
	}

	if os.Geteuid() != 0 {
		if err := install.Uninstall(context.Background(), dir, false, os.Stderr); !errors.Is(err, install.ErrInstall) {
			t.Errorf("uninstall by an ordinary user: %v", err)
		}
	}
}

func TestOnlyAnotherProcessNumberMeansTheNewProgramTookOver(t *testing.T) {
	t.Parallel()

	for now, want := range map[string]bool{"412": true, "411": false, "0": false, "": false, "[not set]": false, "-1": false} {
		if got := install.HasTakenOver("411", now); got != want {
			t.Errorf("after 411 the answer %q counts as %v, want %v", now, got, want)
		}
	}
}
