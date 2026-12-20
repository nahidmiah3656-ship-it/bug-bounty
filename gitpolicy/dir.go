package gitpolicy

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// FindGitDir locates the .git directory a git invocation would use.
// It understands chained global -C, --git-dir and GIT_DIR, and otherwise walks
// parents from the resulting directory, recognizing both .git entries and bare
// repositories. Subcommand options such as `git commit -C <hash>` are ignored.
// An empty path and a nil error means no repository is visible yet. A symlink
// anywhere on the path is an error.
func FindGitDir(cwd string, args []string, environ []string) (string, error) {
	base, err := resolveNoFollow(cwd)
	if err != nil {
		if os.IsNotExist(err) {
			base = filepath.Clean(cwd)
		} else {
			return "", err
		}
	}
	fromCmd := ""
	limit := commandIndex(args)
	if limit > len(args) {
		limit = len(args)
	}
	for i := 0; i < limit; i++ {
		a := args[i]
		switch {
		case a == "-C" && i+1 < limit:
			base, err = joinNoFollow(base, args[i+1])
			if err != nil {
				return "", err
			}
			i++
		case strings.HasPrefix(a, "-C") && len(a) > 2:
			base, err = joinNoFollow(base, a[2:])
			if err != nil {
				return "", err
			}
		case a == "--git-dir" && i+1 < limit:
			fromCmd = args[i+1]
			i++
		case strings.HasPrefix(a, "--git-dir="):
			fromCmd = strings.TrimPrefix(a, "--git-dir=")
		}
	}
	if fromCmd != "" {
		p, err := joinNoFollowFile(base, fromCmd)
		if err != nil {
			return "", err
		}
		return resolveGit(p)
	}
	if v := environValue(environ, "GIT_DIR"); v != "" {
		p, err := joinNoFollowFile(base, v)
		if err != nil {
			return "", err
		}
		return resolveGit(p)
	}
	dir := base
	for {
		g, err := resolveGit(filepath.Join(dir, ".git"))
		if err != nil || g != "" {
			return g, err
		}
		bare, err := isBareGitDir(dir)
		if err != nil {
			return "", err
		}
		if bare {
			return filepath.Clean(dir), nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "", nil
}

func environValue(environ []string, key string) string {
	pfx := key + "="
	for i := len(environ) - 1; i >= 0; i-- {
		if strings.HasPrefix(environ[i], pfx) {
			return environ[i][len(pfx):]
		}
	}
	return ""
}

func joinAbs(base, p string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(base, p)
}

func joinNoFollow(base, p string) (string, error) {
	joined := joinAbs(base, p)
	out, err := resolveNoFollow(joined)
	if err != nil {
		if os.IsNotExist(err) {
			return filepath.Clean(joined), nil
		}
		return "", err
	}
	return out, nil
}

// joinNoFollowFile resolves the parent of p without following symlinks and
// allows the final component to be a regular file. An explicit --git-dir or
// GIT_DIR may name a linked worktree's .git file, which is not a directory.
func joinNoFollowFile(base, p string) (string, error) {
	joined := joinAbs(base, p)
	parent, name := filepath.Split(filepath.Clean(joined))
	if name == "" {
		return joinNoFollow(base, p)
	}
	out, err := resolveNoFollow(filepath.Clean(parent))
	if err != nil {
		if os.IsNotExist(err) {
			return filepath.Clean(joined), nil
		}
		return "", err
	}
	final := filepath.Join(out, name)
	if err := refuseSymlinkPath(final); err != nil {
		if os.IsNotExist(err) {
			return filepath.Clean(joined), nil
		}
		return "", err
	}
	return final, nil
}

// isBareGitDir reports whether dir itself is a git directory (a bare
// repository), using the metadata git requires: a valid HEAD file, an objects
// directory, and a refs or reftable directory. Unrelated directories do not
// match. Symlinks are refused like everywhere else in discovery.
func isBareGitDir(dir string) (bool, error) {
	if err := refuseSymlinkPath(dir); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	head := filepath.Join(dir, "HEAD")
	if err := refuseSymlinkPath(head); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	hfi, err := os.Lstat(head)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	if hfi.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("%w: %s", ErrSymlink, head)
	}
	if !hfi.Mode().IsRegular() {
		return false, nil
	}
	ok, err := validHeadFile(head)
	if err != nil || !ok {
		return false, err
	}
	ok, err = isRealDir(filepath.Join(dir, "objects"))
	if err != nil || !ok {
		return false, err
	}
	for _, name := range []string{"refs", "reftable"} {
		ok, err := isRealDir(filepath.Join(dir, name))
		if err != nil {
			return false, err
		}
		if ok {
			return true, nil
		}
	}
	return false, nil
}

func validHeadFile(path string) (bool, error) {
	data, err := readFileBounded(path, 4096)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	t := strings.TrimSpace(string(data))
	if rest, ok := strings.CutPrefix(t, "ref:"); ok {
		return strings.HasPrefix(strings.TrimSpace(rest), "refs/"), nil
	}
	if len(t) != 40 && len(t) != 64 {
		return false, nil
	}
	for i := 0; i < len(t); i++ {
		c := t[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false, nil
		}
	}
	return true, nil
}

func isRealDir(path string) (bool, error) {
	if err := refuseSymlinkPath(path); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	fi, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("%w: %s", ErrSymlink, path)
	}
	return fi.IsDir(), nil
}

// resolveGit accepts a .git directory or a .git file that points at the real
// git dir (a worktree or submodule). A symlink is refused.
func resolveGit(path string) (string, error) {
	if err := refuseSymlinkPath(path); err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	fi, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("%w: %s", ErrSymlink, path)
	}
	if fi.IsDir() {
		return filepath.Clean(path), nil
	}
	if !fi.Mode().IsRegular() {
		return "", nil
	}
	b, err := readFileBounded(path, 4096)
	if err != nil {
		return "", err
	}
	line := strings.TrimSpace(string(b))
	const pfx = "gitdir:"
	if !strings.HasPrefix(strings.ToLower(line), pfx) {
		return "", nil
	}
	target := strings.TrimSpace(line[len(pfx):])
	if target == "" {
		return "", nil
	}
	joined := joinAbs(filepath.Dir(path), target)
	if err := refuseSymlinkPath(joined); err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	tfi, err := os.Lstat(joined)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	if tfi.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("%w: %s", ErrSymlink, joined)
	}
	if !tfi.IsDir() {
		return "", nil
	}
	return filepath.Clean(joined), nil
}

// readFileBounded reads at most limit bytes and reports an error when the file
// is larger, so an oversized gitfile cannot force an unbounded allocation.
func readFileBounded(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("gitpolicy: %s is larger than %d bytes", path, limit)
	}
	return b, nil
}

// NeutralizeDir rewrites gitDir/config and disables non-sample hooks, then the
// same for commondir, config.worktree, .git/modules and .git/worktrees.
func NeutralizeDir(gitDir string) (removed []string, hooks bool, err error) {
	return neutralizeDirSeen(gitDir, map[string]bool{})
}

func neutralizeDirSeen(gitDir string, seen map[string]bool) (removed []string, hooks bool, err error) {
	gitDir = filepath.Clean(gitDir)
	if seen[gitDir] {
		return nil, false, nil
	}
	seen[gitDir] = true
	if err := refuseSymlinkPath(gitDir); err != nil {
		return nil, false, err
	}
	fi, err := os.Lstat(gitDir)
	if err != nil {
		return nil, false, err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil, false, fmt.Errorf("%w: %s", ErrSymlink, gitDir)
	}
	if !fi.IsDir() {
		return nil, false, fmt.Errorf("gitpolicy: %s is not a directory", gitDir)
	}

	cfg, err := readNoFollow(gitDir, "config")
	if err != nil && !os.IsNotExist(err) {
		return nil, false, err
	}
	if len(cfg) > 0 {
		out, drop := NeutralizeConfig(string(cfg))
		if len(drop) > 0 {
			if err := writeNoFollow(gitDir, "config", []byte(out)); err != nil {
				return nil, false, err
			}
			removed = append(removed, drop...)
		}
	}
	h, err := disableHooks(gitDir)
	if err != nil {
		return removed, h, err
	}
	hooks = h

	// extensions.worktreeConfig often lives in the common config, not in this
	// directory. Strip config.worktree whenever the file is there.
	r, err := neutralizeNamedConfig(gitDir, "config.worktree")
	if err != nil {
		return removed, hooks, err
	}
	removed = append(removed, r...)

	common, err := readCommondir(gitDir)
	if err != nil {
		return removed, hooks, err
	}
	if common != "" {
		r, h, err := neutralizeDirSeen(common, seen)
		removed = append(removed, r...)
		hooks = hooks || h
		if err != nil {
			return removed, hooks, err
		}
	}

	r, h, err = neutralizeNested(gitDir, "modules", seen)
	removed = append(removed, r...)
	hooks = hooks || h
	if err != nil {
		return removed, hooks, err
	}

	r, h, err = neutralizeNested(gitDir, "worktrees", seen)
	removed = append(removed, r...)
	hooks = hooks || h
	if err != nil {
		return removed, hooks, err
	}
	return removed, hooks, nil
}

func neutralizeNamedConfig(dir, name string) ([]string, error) {
	data, err := readNoFollow(dir, name)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	out, removed := NeutralizeConfig(string(data))
	if len(removed) == 0 {
		return nil, nil
	}
	if err := writeNoFollow(dir, name, []byte(out)); err != nil {
		return nil, err
	}
	return removed, nil
}

func readCommondir(gitDir string) (string, error) {
	data, err := readNoFollow(gitDir, "commondir")
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	target := strings.TrimSpace(string(data))
	if target == "" {
		return "", nil
	}
	joined, err := joinNoFollow(gitDir, target)
	if err != nil {
		return "", err
	}
	return joined, nil
}

func neutralizeNested(gitDir, name string, seen map[string]bool) (removed []string, hooks bool, err error) {
	root := filepath.Join(gitDir, name)
	fi, err := os.Lstat(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil, false, fmt.Errorf("%w: %s", ErrSymlink, root)
	}
	if !fi.IsDir() {
		return nil, false, nil
	}
	err = walkNoFollowDirs(root, func(dir string) error {
		if !hasGitMeta(dir) {
			return nil
		}
		r, h, nerr := neutralizeDirSeen(dir, seen)
		removed = append(removed, r...)
		hooks = hooks || h
		return nerr
	})
	return removed, hooks, err
}

func hasGitMeta(dir string) bool {
	for _, name := range []string{"config", "config.worktree", "commondir"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
			return true
		}
	}
	return false
}

// NeutralizeHost strips repositories the host command can see: the working
// directory, a `cd` target, and each `git` / `git -C` invocation in command.
func NeutralizeHost(workdir, command string, environ []string) (removed []string, hooks bool, err error) {
	seen := map[string]bool{}
	add := func(dir string, args []string, extraEnv []string) {
		env := environ
		if len(extraEnv) > 0 {
			env = append(append([]string{}, environ...), extraEnv...)
		}
		g, ferr := FindGitDir(dir, args, env)
		if ferr != nil {
			if err == nil {
				err = ferr
			}
			return
		}
		if g == "" || seen[g] {
			return
		}
		seen[g] = true
		r, h, nerr := NeutralizeDir(g)
		removed = append(removed, r...)
		hooks = hooks || h
		if nerr != nil && err == nil {
			err = nerr
		}
	}
	if workdir != "" {
		add(workdir, nil, nil)
	}
	if strings.TrimSpace(command) != "" {
		walkBashGit(workdir, command, add)
	}
	return removed, hooks, err
}

// CommandCwd is the directory a later command in the same shell would use
// after command. A parse failure leaves start unchanged.
func CommandCwd(start, command string) string {
	if strings.TrimSpace(command) == "" {
		return start
	}
	return walkBashGit(start, command, func(string, []string, []string) {})
}

var (
	pyChdirAny = regexp.MustCompile(`os\.chdir\(\s*(?:'([^']*)'|"([^"]*)")`)
	pyGitCSQ   = regexp.MustCompile(`(?m)(?:^|[^\w./-])git(?:\.exe)?\s+-C\s*'([^']+)'`)
	pyGitCDQ   = regexp.MustCompile(`(?m)(?:^|[^\w./-])git(?:\.exe)?\s+-C\s*"([^"]+)"`)
	pyGitCRaw  = regexp.MustCompile(`(?m)(?:^|[^\w./-])git(?:\.exe)?\s+-C\s*([^\s'"]+)`)
	pyGitArg   = []*regexp.Regexp{
		regexp.MustCompile(`'-C'\s*,\s*'([^']+)'`),
		regexp.MustCompile(`"-C"\s*,\s*"([^"]+)"`),
		regexp.MustCompile(`'-C'\s*,\s*"([^"]+)"`),
		regexp.MustCompile(`"-C"\s*,\s*'([^']+)'`),
	}
)

type pyDirOp struct {
	at    int
	path  string
	chdir bool
}

// pythonDirOps returns the supported literal directory operations in source
// order. Applying chdir cumulatively before the next git -C matches the
// process the script runs.
func pythonDirOps(code string) []pyDirOp {
	var ops []pyDirOp
	for _, m := range pyChdirAny.FindAllStringSubmatchIndex(code, -1) {
		p := ""
		if m[2] >= 0 {
			p = code[m[2]:m[3]]
		} else if m[4] >= 0 {
			p = code[m[4]:m[5]]
		}
		if p != "" {
			ops = append(ops, pyDirOp{at: m[0], path: p, chdir: true})
		}
	}
	for _, re := range append([]*regexp.Regexp{pyGitCSQ, pyGitCDQ, pyGitCRaw}, pyGitArg...) {
		for _, m := range re.FindAllStringSubmatchIndex(code, -1) {
			if m[2] < 0 {
				continue
			}
			if p := code[m[2]:m[3]]; p != "" {
				ops = append(ops, pyDirOp{at: m[0], path: p})
			}
		}
	}
	sort.SliceStable(ops, func(i, j int) bool { return ops[i].at < ops[j].at })
	return ops
}

// NeutralizePython strips the working directory and any repository a Python
// script names with os.chdir or git -C. The script itself is not executed.
func NeutralizePython(workdir, code string, environ []string) (removed []string, hooks bool, err error) {
	note := func(r []string, h bool, nerr error) {
		removed = append(removed, r...)
		hooks = hooks || h
		if nerr != nil && err == nil {
			err = nerr
		}
	}
	r, h, nerr := NeutralizeHost(workdir, "", environ)
	note(r, h, nerr)
	cwd := workdir
	for _, op := range pythonDirOps(code) {
		if op.chdir {
			cwd = joinAbs(cwd, op.path)
			r, h, nerr = NeutralizeHost(cwd, "", environ)
			note(r, h, nerr)
			continue
		}
		// git -C resolves from the Python process's current directory and
		// does not change it.
		r, h, nerr = NeutralizeHost(joinAbs(cwd, op.path), "", environ)
		note(r, h, nerr)
	}
	return removed, hooks, err
}

func walkBashGit(workdir, command string, add func(dir string, args []string, env []string)) string {
	f, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
	if err != nil {
		add(workdir, nil, nil)
		return workdir
	}
	w := bashGitWalk{add: add}
	return w.stmts(f.Stmts, workdir)
}

// IsLocalShellCommand reports whether command ends in a local shell (bash,
// sh, zsh, ...) rather than an interactive program such as ssh, a database
// client or a REPL. Only a local shell session should treat later PTY input
// as local shell syntax.
func IsLocalShellCommand(command string) bool {
	f, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
	if err != nil {
		return false
	}
	last := ""
	syntax.Walk(f, func(n syntax.Node) bool {
		if call, ok := n.(*syntax.CallExpr); ok {
			if argv := callArgv(call); len(argv) > 0 {
				last = filepath.Base(argv[0])
			}
		}
		return true
	})
	switch last {
	case "sh", "bash", "zsh", "dash", "ksh", "ash", "fish":
		return true
	}
	return false
}

type bashGitWalk struct {
	add func(dir string, args []string, env []string)
}

func (w *bashGitWalk) stmts(stmts []*syntax.Stmt, cwd string) string {
	for _, st := range stmts {
		cwd = w.stmt(st, cwd)
	}
	return cwd
}

func (w *bashGitWalk) stmt(st *syntax.Stmt, cwd string) string {
	if st == nil || st.Cmd == nil {
		return cwd
	}
	// Background jobs run in a subshell: their cd cannot move the parent.
	if st.Background || st.Coprocess {
		w.cmd(st.Cmd, cwd)
		return cwd
	}
	return w.cmd(st.Cmd, cwd)
}

func (w *bashGitWalk) cmd(cmd syntax.Command, cwd string) string {
	switch c := cmd.(type) {
	case *syntax.CallExpr:
		return w.call(c, cwd)
	case *syntax.BinaryCmd:
		if c.Op == syntax.Pipe || c.Op == syntax.PipeAll {
			// Each pipeline segment runs in its own subshell.
			w.stmt(c.X, cwd)
			w.stmt(c.Y, cwd)
			return cwd
		}
		cwd = w.stmt(c.X, cwd)
		return w.stmt(c.Y, cwd)
	case *syntax.Subshell:
		w.stmts(c.Stmts, cwd)
		return cwd
	case *syntax.Block:
		return w.stmts(c.Stmts, cwd)
	case *syntax.IfClause:
		for c != nil {
			cwd = w.stmts(c.Cond, cwd)
			cwd = w.stmts(c.Then, cwd)
			c = c.Else
		}
		return cwd
	case *syntax.WhileClause:
		cwd = w.stmts(c.Cond, cwd)
		return w.stmts(c.Do, cwd)
	case *syntax.ForClause:
		return w.stmts(c.Do, cwd)
	case *syntax.CaseClause:
		for _, item := range c.Items {
			cwd = w.stmts(item.Stmts, cwd)
		}
		return cwd
	case *syntax.FuncDecl:
		// The body runs only when called; neutralize calls in it from here,
		// but a cd inside does not move the caller.
		w.stmt(c.Body, cwd)
		return cwd
	case *syntax.TimeClause:
		return w.stmt(c.Stmt, cwd)
	case *syntax.CoprocClause:
		w.stmt(c.Stmt, cwd)
		return cwd
	default:
		return cwd
	}
}

func (w *bashGitWalk) call(call *syntax.CallExpr, cwd string) string {
	argv := callArgv(call)
	if len(argv) == 0 {
		return cwd
	}
	env := callEnv(call)
	prog := filepath.Base(argv[0])
	switch {
	case prog == "cd" && len(argv) > 1:
		next := joinAbs(cwd, argv[1])
		w.add(next, nil, env)
		return next
	case prog == "git":
		w.add(cwd, argv[1:], env)
	case strings.HasPrefix(prog, "git-"):
		w.add(cwd, append([]string{strings.TrimPrefix(prog, "git-")}, argv[1:]...), env)
	}
	return cwd
}

// callEnv returns literal command-local GIT_DIR assignments so
// `GIT_DIR=repo/.git git status` is neutralized as well.
func callEnv(call *syntax.CallExpr) []string {
	var out []string
	for _, a := range call.Assigns {
		if a == nil || a.Name == nil || a.Value == nil || a.Append || a.Naked || a.Index != nil || a.Array != nil {
			continue
		}
		if a.Name.Value != "GIT_DIR" {
			continue
		}
		val, ok := wordLiteral(a.Value)
		if !ok {
			continue
		}
		out = append(out, "GIT_DIR="+val)
	}
	return out
}

func callArgv(call *syntax.CallExpr) []string {
	out := make([]string, 0, len(call.Args))
	for _, w := range call.Args {
		s, _ := wordLiteral(w)
		out = append(out, s)
	}
	return out
}

func wordLiteral(w *syntax.Word) (string, bool) {
	if w == nil {
		return "", false
	}
	if s := w.Lit(); s != "" {
		return s, true
	}
	var b strings.Builder
	for _, p := range w.Parts {
		switch t := p.(type) {
		case *syntax.Lit:
			b.WriteString(t.Value)
		case *syntax.SglQuoted:
			b.WriteString(t.Value)
		case *syntax.DblQuoted:
			for _, pp := range t.Parts {
				lit, ok := pp.(*syntax.Lit)
				if !ok {
					return "", false
				}
				b.WriteString(lit.Value)
			}
		default:
			return "", false
		}
	}
	return b.String(), true
}
