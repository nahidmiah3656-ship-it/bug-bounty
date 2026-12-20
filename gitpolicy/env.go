package gitpolicy

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// Env is the override set for the worker container. hooksPath points at an
// empty directory on that image's read-only root. GIT_CONFIG_GLOBAL and
// GIT_CONFIG_NOSYSTEM keep $HOME/.gitconfig and /etc/gitconfig from running.
func Env() []string { return gitEnv(NoHooksDir) }

// EnvFingerprint identifies the exact override set Env installs in a worker.
// Sandboxes record it so a runner whose Env changed replaces a stale worker
// instead of reusing one that lacks the current Git protections.
func EnvFingerprint() string {
	h := sha256.New()
	for _, kv := range Env() {
		h.Write([]byte(kv))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}

// EnvHost is Env with a host-side empty hooks directory. The worker image path
// is not created on the panel, so EnvHost makes one under the temp directory.
func EnvHost() []string {
	dir := hostNoHooksDir()
	_ = os.MkdirAll(dir, 0o700)
	return gitEnv(dir)
}

func hostNoHooksDir() string {
	return filepath.Join(os.TempDir(), "artex-no-hooks")
}

func gitEnv(hooksPath string) []string {
	pairs := safeOverrides(hooksPath)
	out := make([]string, 0, 3+2*len(pairs))
	out = append(out,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL="+nullConfig(),
		"GIT_CONFIG_COUNT="+strconv.Itoa(len(pairs)),
	)
	for i, p := range pairs {
		n := strconv.Itoa(i)
		out = append(out, "GIT_CONFIG_KEY_"+n+"="+p[0], "GIT_CONFIG_VALUE_"+n+"="+p[1])
	}
	return out
}

func nullConfig() string {
	if runtime.GOOS == "windows" {
		return "NUL"
	}
	return NullConfig
}

// ScrubEnv drops environment entries that inject git config, replace the
// helper directory, or run a pager/editor/askpass/proxy. GIT_DIR is kept: it
// selects the repository, and that repository is neutralized before git runs.
func ScrubEnv(environ []string) []string {
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || hostileGitEnv(k) {
			continue
		}
		out = append(out, kv)
	}
	return out
}
