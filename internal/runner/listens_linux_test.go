package runner_test

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/umpty/swaplive/internal/ignore"
)

// The tables and the open files are those of this machine; only the list of the unit's processes is made up.
func TestTheRealTablesOfTheKernelNameTheProcessThatListens(t *testing.T) {
	t.Parallel()

	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { ignore.Err(listener.Close()) })

	address, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatal("not a tcp address")
	}

	for name, test := range map[string]struct {
		pid  int
		want bool
	}{
		"the process that listens": {os.Getpid(), true},
		"another process":          {1, false},
	} {
		run := system(t, "", "")
		run.Proc = ""

		list := filepath.Join(run.Cgroups, "system.slice", unitName+".service", "cgroup.procs")
		if writeErr := os.WriteFile(list, []byte(strconv.Itoa(test.pid)+"\n"), 0o600); writeErr != nil {
			t.Fatal(writeErr)
		}

		got, listenErr := run.Listens(context.Background(), unitName, address.Port)
		if listenErr != nil || got != test.want {
			t.Errorf("%s: %v %v, want %v", name, got, listenErr, test.want)
		}
	}
}
