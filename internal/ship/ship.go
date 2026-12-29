// Package ship reads ship.toml, the file in a repository that says how to build, start and check it.
package ship

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"github.com/BurntSushi/toml"
)

const (
	// File is the name of the settings file in the root of a repository.
	File = "ship.toml"

	maxFile        = 16 << 10
	maxCommand     = 1024
	defaultCheck   = "/health"
	defaultSeconds = 30
	defaultBuild   = 600
	defaultMemory  = "1G"
	maxSeconds     = 3600
	maxKeep        = 100
)

// ErrConfig is wrapped by every complaint about ship.toml.
var ErrConfig = errors.New("ship.toml")

var settingName = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

var memory = regexp.MustCompile(`^[1-9]\d{0,5}[MG]$`)

// Config is what a repository says about itself.
type Config struct {
	Build        string `json:"build"         toml:"build"`
	Start        string `json:"start"         toml:"start"`
	Check        string `json:"check"         toml:"check"`
	Migrate      string `json:"migrate"       toml:"migrate"`
	CheckTimeout int    `json:"check_timeout" toml:"check_timeout"`
	Drain        int    `json:"drain"         toml:"drain"`
	BuildTimeout int    `json:"build_timeout" toml:"build_timeout"`
	BuildMemory  string `json:"build_memory"  toml:"build_memory"`
	Keep         int    `json:"keep"          toml:"keep"`
	// BuildEnv names the settings that the build may see. The build sees no other.
	BuildEnv []string `json:"build_env" toml:"build_env"`
}

// Parse reads and validates the content of a ship.toml.
func Parse(data []byte) (Config, error) {
	if len(data) > maxFile {
		return Config{}, fmt.Errorf("%w: larger than %d bytes", ErrConfig, maxFile)
	}

	var config Config

	meta, err := toml.Decode(string(data), &config)
	if err != nil {
		return Config{}, fmt.Errorf("%w: %s", ErrConfig, strings.ReplaceAll(err.Error(), "\n", " "))
	}

	if unknown := meta.Undecoded(); len(unknown) > 0 {
		return Config{}, fmt.Errorf("%w: unknown key %q, known are build, start, check, migrate, check_timeout, drain, build_timeout, build_memory, keep, build_env", ErrConfig, unknown[0].String())
	}

	config.defaults()

	if err := config.validate(); err != nil {
		return Config{}, err
	}

	return config, nil
}

func (c *Config) defaults() {
	if c.Check == "" {
		c.Check = defaultCheck
	}

	if c.CheckTimeout == 0 {
		c.CheckTimeout = defaultSeconds
	}

	if c.Drain == 0 {
		c.Drain = defaultSeconds
	}

	if c.BuildTimeout == 0 {
		c.BuildTimeout = defaultBuild
	}

	if c.BuildMemory == "" {
		c.BuildMemory = defaultMemory
	}
}

func (c *Config) validate() error { //nolint:cyclop // one check after the other
	if strings.TrimSpace(c.Start) == "" {
		return fmt.Errorf("%w: start is missing, it is the command that runs the application and listens on $PORT", ErrConfig)
	}

	if err := c.validateText(); err != nil {
		return err
	}

	for _, name := range c.BuildEnv {
		if !settingName.MatchString(name) {
			return fmt.Errorf("%w: build_env names %q, which is not the name of a setting (capital letters, digits, underscores)", ErrConfig, name)
		}
	}

	if c.Keep < 0 || c.Keep > maxKeep {
		return fmt.Errorf("%w: keep must be between 1 and %d releases", ErrConfig, maxKeep)
	}

	for name, seconds := range map[string]int{"check_timeout": c.CheckTimeout, "drain": c.Drain, "build_timeout": c.BuildTimeout} {
		if seconds < 1 || seconds > maxSeconds {
			return fmt.Errorf("%w: %s must be between 1 and %d seconds", ErrConfig, name, maxSeconds)
		}
	}

	if !memory.MatchString(c.BuildMemory) {
		return fmt.Errorf("%w: build_memory is a number with M or G, as in 1G", ErrConfig)
	}

	return nil
}

func (c *Config) validateText() error {
	for name, command := range map[string]string{"build": c.Build, "start": c.Start, "migrate": c.Migrate} {
		if len(command) > maxCommand || strings.ContainsFunc(command, unicode.IsControl) {
			return fmt.Errorf("%w: %s must be one line of at most %d characters without control characters", ErrConfig, name, maxCommand)
		}
	}

	bad := func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) || r == '#' }
	if !strings.HasPrefix(c.Check, "/") || len(c.Check) > maxCommand || strings.ContainsFunc(c.Check, bad) {
		return fmt.Errorf("%w: check must be a path that starts with / and has no spaces", ErrConfig)
	}

	return nil
}
