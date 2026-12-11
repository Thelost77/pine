package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Thelost77/pine/internal/spruce/config"
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "spruce-app-test-config-*")
	if err != nil {
		panic(err)
	}

	// os.UserConfigDir reads XDG_CONFIG_HOME on Linux, HOME on macOS, and
	// AppData on Windows.
	for _, name := range []string{"XDG_CONFIG_HOME", "HOME", "AppData"} {
		if err := os.Setenv(name, dir); err != nil {
			panic(err)
		}
	}
	// A test that saves the config must not write to the config of the user.
	if got := config.ConfigDir(); !strings.HasPrefix(got, dir+string(filepath.Separator)) {
		_ = os.RemoveAll(dir)
		fmt.Fprintf(os.Stderr, "config.ConfigDir() = %q is outside the test directory %q\n", got, dir)
		os.Exit(1)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
