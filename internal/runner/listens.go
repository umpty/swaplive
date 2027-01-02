package runner

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const (
	procDir      = "/proc"
	cgroupDir    = "/sys/fs/cgroup"
	stateListen  = "0A"
	socketFields = 10
	localField   = 1
	stateField   = 3
	inodeField   = 9
)

// receivers are the local addresses, as the kernel writes them, whose listener gets a connection to 127.0.0.1.
func receivers() []string {
	return []string{
		"0100007F",
		"00000000",
		"00000000000000000000000000000000",
		"0000000000000000FFFF00000100007F",
	}
}

// Listens reports whether a connection to the port on 127.0.0.1 reaches a process of the unit and no other.
func (s Systemd) Listens(ctx context.Context, unit string, port int) (bool, error) {
	sockets, err := s.listeners(port)
	if err != nil || len(sockets) == 0 {
		return false, err
	}

	held, err := s.socketsOf(ctx, unit)
	if err != nil {
		return false, err
	}

	for _, inode := range sockets {
		if !held[inode] {
			return false, nil
		}
	}

	return true, nil
}

func (s Systemd) proc(parts ...string) string {
	root := s.Proc
	if root == "" {
		root = procDir
	}

	return filepath.Join(append([]string{root}, parts...)...)
}

// listeners returns the inodes of the sockets that listen for the port.
func (s Systemd) listeners(port int) ([]string, error) {
	var inodes []string

	want := fmt.Sprintf(":%04X", port)

	for _, table := range []string{"tcp", "tcp6"} {
		data, err := os.ReadFile(s.proc("net", table))
		if errors.Is(err, fs.ErrNotExist) && table == "tcp6" {
			continue
		}

		if err != nil {
			return nil, fmt.Errorf("read who listens: %w", err)
		}

		for line := range strings.SplitSeq(string(data), "\n") {
			fields := strings.Fields(line)
			if len(fields) < socketFields || fields[stateField] != stateListen {
				continue
			}

			address, found := strings.CutSuffix(fields[localField], want)
			if found && slices.Contains(receivers(), address) {
				inodes = append(inodes, fields[inodeField])
			}
		}
	}

	return inodes, nil
}

// socketsOf returns the inodes of the sockets that the processes of a unit hold.
func (s Systemd) socketsOf(ctx context.Context, unit string) (map[string]bool, error) { //nolint:cyclop // one walk from the unit to its sockets
	group, err := exec.CommandContext(ctx, s.tool("systemctl"), "show", "--property=ControlGroup", "--value", unit+".service").Output() //nolint:gosec // the command and its arguments are made by swaplive, not taken from a request
	if err != nil {
		return nil, fmt.Errorf("find the processes of %s: %w", unit, err)
	}

	path := strings.TrimSpace(string(group))
	if path == "" {
		return map[string]bool{}, nil
	}

	root := s.Cgroups
	if root == "" {
		root = cgroupDir
	}

	data, err := os.ReadFile(filepath.Join(root, path, "cgroup.procs")) //nolint:gosec // the group systemd named
	if err != nil {
		return nil, fmt.Errorf("find the processes of %s: %w", unit, err)
	}

	held := map[string]bool{}

	for pid := range strings.FieldsSeq(string(data)) {
		if _, err := strconv.Atoi(pid); err != nil {
			continue
		}

		// A process may end while it is looked at: what it held is then not there.
		entries, err := os.ReadDir(s.proc(pid, "fd"))
		if err != nil {
			continue
		}

		for _, entry := range entries {
			target, err := os.Readlink(s.proc(pid, "fd", entry.Name()))
			if err != nil {
				continue
			}

			if inode, found := strings.CutPrefix(target, "socket:["); found {
				held[strings.TrimSuffix(inode, "]")] = true
			}
		}
	}

	return held, nil
}
