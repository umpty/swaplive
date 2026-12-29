// Package envfile reads the settings of a release and starts a command with them.
package envfile

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
)

// Load reads a file of settings written by the store. An empty path gives none.
func Load(path string) (map[string]string, error) {
	values := map[string]string{}
	if path == "" {
		return values, nil
	}

	data, err := os.ReadFile(path) //nolint:gosec // the path is built by swaplive from names it checked
	if err != nil {
		return nil, fmt.Errorf("read settings: %w", err)
	}

	if err := json.Unmarshal(data, &values); err != nil {
		return nil, fmt.Errorf("parse settings: %w", err)
	}

	return values, nil
}

// Environ adds settings to an environment. A setting wins over a value that is already there.
func Environ(base []string, values map[string]string) []string {
	out := make([]string, 0, len(base)+len(values))

	for _, entry := range base {
		name, _, _ := strings.Cut(entry, "=")
		if _, replaced := values[name]; !replaced {
			out = append(out, entry)
		}
	}

	for name, value := range values {
		out = append(out, name+"="+value)
	}

	slices.Sort(out)

	return out
}
