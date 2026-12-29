package control

import (
	"fmt"
	"net"
	"os"
	"regexp"
	"strings"

	"github.com/umpty/swaplive/internal/ignore"
)

var (
	hintRule = regexp.MustCompile(`^ssh [a-z_][a-z0-9_-]{0,31}@[0-9A-Za-z.:-]{1,255}$`)
	hostRule = regexp.MustCompile(`^[0-9A-Za-z.:-]{1,255}$`)
)

// Hint is the start of a command that works from the machine of the person who is connected.
func Hint(user string, getenv func(string) string) string {
	fields := strings.Fields(getenv("SSH_CONNECTION"))

	host := ""
	if len(fields) == 4 && net.ParseIP(fields[2]) != nil {
		host = fields[2]
	}

	if host == "" {
		host = ignore.Val(os.Hostname())
	}

	hint := fmt.Sprintf("ssh %s@%s", user, host)
	if !hintRule.MatchString(hint) || !hostRule.MatchString(host) {
		return hintLocal
	}

	return hint
}

func validHint(hint string) string {
	if hint == hintLocal || hintRule.MatchString(hint) {
		return hint
	}

	return hintLocal
}
