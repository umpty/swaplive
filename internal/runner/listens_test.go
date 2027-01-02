package runner_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/umpty/swaplive/internal/runner"
)

const (
	tableHead = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"
	unitName  = "swaplive-shop.1-8080"
)

func row(local, state, inode string) string {
	return "   0: " + local + " 00000000:0000 " + state + " 00000000:00000000 00:00000000 00000000  1000        0 " + inode + " 1 0000000000000000\n"
}

// system is a made up /proc and cgroup tree in which process 41 belongs to the unit and holds socket 111.
func system(t *testing.T, v4, v6 string) runner.Systemd {
	t.Helper()

	s := newStubs(t, map[string]string{toolCtl: "echo /system.slice/" + unitName + ".service"})
	proc, groups := t.TempDir(), t.TempDir()

	for path, content := range map[string]string{
		filepath.Join(proc, "net", "tcp"):                                          tableHead + v4,
		filepath.Join(proc, "net", "tcp6"):                                         tableHead + v6,
		filepath.Join(groups, "system.slice", unitName+".service", "cgroup.procs"): "41\n42\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.MkdirAll(filepath.Join(proc, "41", "fd"), 0o750); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink("socket:[111]", filepath.Join(proc, "41", "fd", "3")); err != nil {
		t.Fatal(err)
	}

	run := s.run
	run.Proc, run.Cgroups = proc, groups

	return run
}

func TestAUnitListensOnlyWhenEveryListenerForThePortIsItsOwn(t *testing.T) {
	t.Parallel()

	const (
		listen = "0A"
		local  = "0100007F:1F90"
		every  = "00000000000000000000000000000000:1F90"
	)

	for name, test := range map[string]struct {
		v4, v6 string
		want   bool
	}{
		"its own on 127.0.0.1":            {row(local, listen, "111"), "", true},
		"its own on every address":        {"", row(every, listen, "111"), true},
		"another program":                 {row(local, listen, "999"), "", false},
		"nobody":                          {"", "", false},
		"its own beside another":          {row(local, listen, "111"), row(every, listen, "999"), false},
		"a connection, not a listener":    {row(local, "01", "111"), "", false},
		"another port":                    {row("0100007F:1F91", listen, "111"), "", false},
		"an address that 127 never meets": {row("0200000A:1F90", listen, "111"), "", false},
	} {
		got, err := system(t, test.v4, test.v6).Listens(context.Background(), unitName, 8080)
		if err != nil || got != test.want {
			t.Errorf("%s: %v %v, want %v", name, got, err, test.want)
		}
	}
}

func TestWhenWhoListensCannotBeReadItIsAnError(t *testing.T) {
	t.Parallel()

	run := system(t, row("0100007F:1F90", "0A", "111"), "")
	run.Cgroups = t.TempDir()

	if ok, err := run.Listens(context.Background(), unitName, 8080); ok || err == nil {
		t.Errorf("unknown processes: %v %v", ok, err)
	}

	run.Proc = t.TempDir()

	if ok, err := run.Listens(context.Background(), unitName, 8080); ok || err == nil {
		t.Errorf("no table: %v %v", ok, err)
	}
}
