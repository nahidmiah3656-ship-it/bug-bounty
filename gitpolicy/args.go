package gitpolicy

import "strings"

// commandIndex is the index of the first git subcommand in args, scanning only
// global options. `git commit -C <hash>` does not treat -C as a directory:
// that -C belongs to commit. `--` ends the global options.
func commandIndex(args []string) int {
	i := 0
	for i < len(args) {
		if args[i] == "--" {
			return i + 1
		}
		next, ok := skipGlobal(args, i)
		if !ok {
			return i
		}
		i = next
	}
	return len(args)
}

func skipGlobal(args []string, i int) (int, bool) {
	if i >= len(args) {
		return i, false
	}
	a := args[i]
	switch {
	case a == "-C" && i+1 < len(args):
		return i + 2, true
	case strings.HasPrefix(a, "-C") && len(a) > 2:
		return i + 1, true
	case a == "-c" && i+1 < len(args):
		return i + 2, true
	case strings.HasPrefix(a, "-c") && len(a) > 2:
		return i + 1, true
	case a == "--git-dir" && i+1 < len(args),
		a == "--work-tree" && i+1 < len(args),
		a == "--namespace" && i+1 < len(args),
		a == "--config-env" && i+1 < len(args),
		a == "--attr-source" && i+1 < len(args):
		return i + 2, true
	case strings.HasPrefix(a, "--git-dir="),
		strings.HasPrefix(a, "--work-tree="),
		strings.HasPrefix(a, "--namespace="),
		strings.HasPrefix(a, "--config-env="),
		strings.HasPrefix(a, "--attr-source="),
		strings.HasPrefix(a, "--exec-path="),
		strings.HasPrefix(a, "--list-cmds="):
		return i + 1, true
	case a == "--exec-path":
		return i + 1, true
	case a == "-h", a == "-p", a == "-P", a == "-v",
		a == "--help", a == "--version", a == "--paginate", a == "--no-pager",
		a == "--html-path", a == "--man-path", a == "--info-path",
		a == "--no-replace-objects", a == "--no-lazy-fetch", a == "--no-advice",
		a == "--bare", a == "--literal-pathspecs", a == "--glob-pathspecs",
		a == "--noglob-pathspecs", a == "--icase-pathspecs",
		a == "--no-optional-locks":
		return i + 1, true
	}
	return i, false
}

// SafeArgs drops a caller -c, --config-env or clone --config that would turn a
// code-executing key back on, then inserts the worker overrides immediately
// before the subcommand. Git only accepts -c in that position. A helper
// invoked as git-upload-pack is rewritten by the wrapper into
// `git -c ... upload-pack` before this runs.
func SafeArgs(args []string) []string {
	cmdIdx := commandIndex(args)
	cmd := ""
	if cmdIdx < len(args) {
		cmd = args[cmdIdx]
	}
	globalDelimiter := -1
	for i := 0; i < cmdIdx; i++ {
		next, ok := skipGlobal(args, i)
		if ok && next > i+1 {
			i = next - 1
			continue
		}
		if args[i] == "--" {
			globalDelimiter = i
			break
		}
	}
	filtered := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		beforeCmd := i < cmdIdx
		afterCmd := cmdIdx < len(args) && i > cmdIdx
		switch {
		case a == "--" && (i == globalDelimiter || afterCmd):
			filtered = append(filtered, args[i:]...)
			i = len(args)
			continue
		case beforeCmd && a == "-c" && i+1 < len(args):
			if hostileOverride(args[i+1]) {
				i++
				continue
			}
		case beforeCmd && strings.HasPrefix(a, "-c") && len(a) > 2 && hostileOverride(a[2:]):
			continue
		case beforeCmd && a == "--config-env" && i+1 < len(args):
			if hostileOverride(args[i+1]) {
				i++
				continue
			}
		case beforeCmd && strings.HasPrefix(a, "--config-env=") && hostileOverride(strings.TrimPrefix(a, "--config-env=")):
			continue
		case afterCmd && (cmd == "clone" || cmd == "init") && a == "--config" && i+1 < len(args):
			if hostileOverride(args[i+1]) {
				i++
				continue
			}
		case afterCmd && (cmd == "clone" || cmd == "init") && strings.HasPrefix(a, "--config=") && hostileOverride(strings.TrimPrefix(a, "--config=")):
			continue
		case afterCmd && cmd == "clone" && isCloneConfigLong(a):
			if key, separate, ok := cloneConfigLongValue(a, args, i); ok {
				if hostileOverride(key) {
					if separate {
						i++
					}
					continue
				}
			}
		case afterCmd && cmd == "clone" && isCloneConfigCluster(a):
			if key, separate, ok := cloneConfigClusterValue(a, args, i); ok {
				if hostileOverride(key) {
					if separate {
						i++
					}
					continue
				}
			}
		}
		filtered = append(filtered, a)
	}
	insert := commandIndex(filtered)
	overrides := safeOverrides(NoHooksDir)
	out := make([]string, 0, len(filtered)+2*len(overrides))
	out = append(out, filtered[:insert]...)
	for _, p := range overrides {
		out = append(out, "-c", p[0]+"="+p[1])
	}
	out = append(out, filtered[insert:]...)
	return out
}

func isCloneConfigLong(arg string) bool {
	for _, prefix := range []string{"--config", "--conf"} {
		if arg == prefix || strings.HasPrefix(arg, prefix+"=") {
			return true
		}
	}
	return false
}

func cloneConfigLongValue(arg string, args []string, i int) (string, bool, bool) {
	for _, prefix := range []string{"--config", "--conf"} {
		if strings.HasPrefix(arg, prefix+"=") {
			return strings.TrimPrefix(arg, prefix+"="), false, true
		}
		if arg == prefix && i+1 < len(args) {
			return args[i+1], true, true
		}
	}
	return "", false, false
}

func isCloneConfigCluster(arg string) bool {
	if len(arg) < 2 || arg[0] != '-' || strings.HasPrefix(arg, "--") {
		return false
	}
	return strings.ContainsRune(arg[1:], 'c')
}

func cloneConfigClusterValue(arg string, args []string, i int) (string, bool, bool) {
	pos := strings.IndexRune(arg[1:], 'c') + 1
	if pos <= 0 {
		return "", false, false
	}
	if pos+1 < len(arg) {
		return arg[pos+1:], false, true
	}
	if i+1 < len(args) {
		return args[i+1], true, true
	}
	return "", false, false
}

// HelperSubcommand maps a dashed git helper basename (git-upload-pack) to the
// subcommand the dispatcher accepts (upload-pack). Empty when argv0 is git.
func HelperSubcommand(argv0 string) string {
	base := argv0
	if i := strings.LastIndexAny(base, `/\`); i >= 0 {
		base = base[i+1:]
	}
	switch base {
	case "", ".", "git", "artex-git", "git-real":
		return ""
	}
	if strings.HasPrefix(base, "git-") {
		return strings.TrimPrefix(base, "git-")
	}
	return ""
}
