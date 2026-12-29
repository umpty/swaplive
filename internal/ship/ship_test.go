package ship_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/umpty/swaplive/internal/ship"
)

func TestParseFillsDefaults(t *testing.T) {
	t.Parallel()

	config, err := ship.Parse([]byte("start = \"./app\"\nbuild = \"go build\"\n"))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	if config.Check != "/health" || config.CheckTimeout != 30 || config.Drain != 30 || config.BuildMemory != "1G" || config.BuildTimeout != 600 {
		t.Errorf("defaults: %+v", config)
	}
}

func TestParseRefusesWhatCannotWork(t *testing.T) {
	t.Parallel()

	for name, input := range map[string]string{
		"no start":       "build = \"x\"\n",
		"unknown key":    "start = \"x\"\nbuld = \"y\"\n",
		"not toml":       "start = = \n",
		"control char":   "start = \"x\\u001b[31m\"\n",
		"long":           "start = \"" + strings.Repeat("x", 2000) + "\"\n",
		"check no slash": "start = \"x\"\ncheck = \"health\"\n",
		"check space":    "start = \"x\"\ncheck = \"/a b\"\n",
		"timeout zero":   "start = \"x\"\ncheck_timeout = -1\n",
		"timeout big":    "start = \"x\"\ndrain = 99999\n",
		"memory":         "start = \"x\"\nbuild_memory = \"lots\"\n",
		"file too large": "start = \"x\"\n# " + strings.Repeat("x", 20000),
	} {
		_, err := ship.Parse([]byte(input))
		if !errors.Is(err, ship.ErrConfig) {
			t.Errorf("%s: error = %v, want ErrConfig", name, err)
		}
	}
}
