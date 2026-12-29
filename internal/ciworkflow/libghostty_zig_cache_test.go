package ciworkflow

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestLibghosttyBuildsSetZigCacheByEnvironment guards the native builds against
// --global-cache-dir, which Zig 0.17 rejects as an unrecognized argument.
func TestLibghosttyBuildsSetZigCacheByEnvironment(t *testing.T) {
	t.Parallel()

	data, err := os.ReadFile(filepath.Join("..", "..", "scripts", "libghostty-native.sh"))
	if err != nil {
		t.Fatal(err)
	}

	script := string(data)
	if strings.Contains(script, `--global-cache-dir "`) {
		t.Error("script passes --global-cache-dir, which Zig 0.17 removed")
	}

	const cacheEnv = `ZIG_GLOBAL_CACHE_DIR="$NATIVE_WORK/zig-global" zig build`

	builds := 0

	for line := range strings.Lines(script) {
		command := strings.TrimSpace(line)
		if strings.HasPrefix(command, "#") || !strings.Contains(command, "zig build") {
			continue
		}

		builds++

		if !strings.HasPrefix(command, cacheEnv) {
			t.Errorf("zig build does not isolate its global cache: %s", command)
		}
	}

	if builds == 0 {
		t.Error("no zig build commands found")
	}
}
