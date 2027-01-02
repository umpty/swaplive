package install

import (
	"bufio"
	"encoding/base64"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/server"
)

const keysMarker = "# placed by swaplive, keys are added below by swaplive install"

const (
	maxComment  = 64
	minFields   = 2
	modeSecret  = 0o600
	modePrivate = 0o700
)

var commentBad = regexp.MustCompile(`[^A-Za-z0-9@._-]`)

func keyTypes() []string {
	return []string{"ssh-ed25519", "ssh-rsa", "ecdsa-sha2-nistp256", "ecdsa-sha2-nistp384", "ecdsa-sha2-nistp521", "sk-ssh-ed25519@openssh.com", "sk-ecdsa-sha2-nistp256@openssh.com"}
}

// Key is one public key line, taken apart.
type Key struct {
	Type, Blob, Comment string
}

// ParseKey checks one public key line.
func ParseKey(line string) (Key, error) {
	fields := strings.Fields(line)
	if len(fields) < minFields || !slices.Contains(keyTypes(), fields[0]) {
		return Key{}, refuse("not a public key (a line that starts with ssh-ed25519 or another key type, without options)")
	}

	if _, err := base64.StdEncoding.DecodeString(fields[1]); err != nil {
		return Key{}, refuse("the key does not decode")
	}

	comment := "key"
	if len(fields) > minFields {
		comment = commentBad.ReplaceAllString(strings.Join(fields[2:], "-"), "_")
		comment = comment[:min(len(comment), maxComment)]
	}

	return Key{Type: fields[0], Blob: fields[1], Comment: comment}, nil
}

func addKeys(options *Options, owner account) error {
	dir := filepath.Join(options.Root, "ship", ".ssh")
	path := filepath.Join(dir, "authorized_keys")

	lines, err := readKeys(path)
	if err != nil {
		return err
	}

	lines, err = withKeys(lines, options)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(dir, modePrivate); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}

	content := keysMarker + "\n" + strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), modeSecret); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}

	for _, p := range []string{dir, path} {
		if err := os.Chown(p, owner.uid, owner.gid); err != nil {
			return fmt.Errorf("give %s away: %w", p, err)
		}
	}

	return nil
}

func withKeys(lines []string, options *Options) ([]string, error) {
	known := map[string]bool{}

	for _, line := range lines {
		if fields := strings.Fields(line); len(fields) >= minFields {
			known[fields[len(fields)-minFields]] = true
		}
	}

	for _, raw := range options.Keys {
		key, err := ParseKey(raw)
		if err != nil {
			return nil, err
		}

		if !known[key.Blob] {
			known[key.Blob] = true
			lines = append(lines, KeyLine(options, key))
		}
	}

	if len(lines) == 0 {
		return nil, refuse("no public key yet: give one with --key FILE, it is the key that may push and run commands")
	}

	return lines, nil
}

func readKeys(path string) ([]string, error) {
	file, err := os.Open(path) //nolint:gosec // the path is built by swaplive from names it checked
	if os.IsNotExist(err) {
		return nil, nil
	}

	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}

	defer func() { ignore.Err(file.Close()) }()

	var lines []string

	scanner := bufio.NewScanner(file)
	for i := 0; scanner.Scan(); i++ {
		switch {
		case i == 0 && scanner.Text() != keysMarker:
			return nil, refuse("%s exists and swaplive did not place it, it is left alone", path)
		case i > 0 && strings.TrimSpace(scanner.Text()) != "":
			lines = append(lines, scanner.Text())
		}
	}

	return lines, nil
}

// KeyLine is the line of authorized_keys for a key: a fixed command, and for a key of one application that name too.
func KeyLine(options *Options, key Key) string {
	app := ""
	if options.KeyApp != "" {
		app = " --app " + options.KeyApp
	}

	return fmt.Sprintf(`command="%s shell --root %s%s",restrict %s %s %s`, options.Bin, options.Root, app, key.Type, key.Blob, key.Comment)
}

// AddKeysTo adds keys to the server that is installed in root, for one application or for all.
func AddKeysTo(root string, lines []string, app string) error {
	config, err := server.LoadConfig(root)
	if err != nil {
		return fmt.Errorf("%w", err)
	}

	if app != "" {
		if _, statErr := os.Stat(filepath.Join(root, "apps", app)); statErr != nil {
			return refuse("there is no app %s", app)
		}
	}

	found, err := user.Lookup(config.ShipUser)
	if err != nil {
		return fmt.Errorf("look up %s: %w", config.ShipUser, err)
	}

	options := &Options{Config: config, Keys: lines, KeyApp: app}

	if err := sameRights(options); err != nil {
		return err
	}

	return addKeys(options, account{ignore.Val(strconv.Atoi(found.Uid)), ignore.Val(strconv.Atoi(found.Gid))})
}

// sameRights refuses a key that is there already with other rights: adding it again would change nothing.
func sameRights(options *Options) error {
	present, err := readKeys(filepath.Join(options.Root, "ship", ".ssh", "authorized_keys"))
	if err != nil {
		return err
	}

	for _, raw := range options.Keys {
		key, err := ParseKey(raw)
		if err != nil {
			return err
		}

		for _, line := range present {
			if !strings.Contains(line, " "+key.Blob+" ") {
				continue
			}

			if !strings.HasPrefix(line, strings.SplitAfter(KeyLine(options, key), `",`)[0]) {
				return refuse("the key %s is there already with other rights, so nothing was changed. Take its line out of authorized_keys first", key.Comment)
			}
		}
	}

	return nil
}
