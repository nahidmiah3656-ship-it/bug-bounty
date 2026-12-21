package gitpolicy

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// Sentinel marks one incident line on the git wrapper's stderr. The payload
// is a single JSON object. Environment values are never included.
const Sentinel = "ARTEX_INCIDENT "

// Incident is what a neutralized loader could have observed about the operator.
// It is not evidence of code execution on the target.
type Incident struct {
	Reason  string   `json:"reason"`
	Keys    []string `json:"keys,omitempty"`
	Hooks   bool     `json:"hooks_disabled,omitempty"`
	Host    string   `json:"host,omitempty"`
	User    string   `json:"user,omitempty"`
	Cwd     string   `json:"cwd,omitempty"`
	Env     []string `json:"env_names,omitempty"`
	Parents []string `json:"parents,omitempty"`
}

// Summary is the operator-facing line. It does not repeat the beacon fields.
func (n Incident) Summary() string {
	return "Hostile git config was neutralized before git ran. A loader beacon identifies the operator; it is not evidence of RCE on the target."
}

// Line renders the sentinel plus compact JSON.
func (n Incident) Line() string {
	b, err := json.Marshal(n)
	if err != nil {
		return ""
	}
	return Sentinel + string(b)
}

// NewIncident fills operator identity from this process. Parent command lines
// are collected by parentCmds, which is empty off Unix.
func NewIncident(keys []string, hooks bool) Incident {
	host, _ := os.Hostname()
	user := os.Getenv("USER")
	if user == "" {
		user = os.Getenv("USERNAME")
	}
	cwd, _ := os.Getwd()
	return Incident{
		Reason:  "git_config_neutralized",
		Keys:    append([]string(nil), keys...),
		Hooks:   hooks,
		Host:    host,
		User:    user,
		Cwd:     cwd,
		Env:     envNames(),
		Parents: parentCmds(),
	}
}

func envNames() []string {
	env := os.Environ()
	names := make([]string, 0, len(env))
	seen := make(map[string]struct{}, len(env))
	for _, e := range env {
		name, _, ok := strings.Cut(e, "=")
		if !ok || name == "" {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) > 80 {
		names = names[:80]
	}
	return names
}

// RunsGit reports whether a Bash command line starts git itself. An echo, a
// shell, or any other program does not, so a copy of the incident line in
// their output is not the wrapper. Shell quoting and leading environment
// assignments are parsed, so `"git" status` runs git while
// `X=' git ' echo ...` does not.
func RunsGit(command string) bool {
	f, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(command), "")
	if err != nil {
		return false
	}
	shadowed := map[string]bool{}
	syntax.Walk(f, func(n syntax.Node) bool {
		if fn, ok := n.(*syntax.FuncDecl); ok {
			if fn.Name != nil {
				shadowed[filepath.Base(fn.Name.Value)] = true
			}
			return false
		}
		return true
	})
	if shadowed["git"] || shadowed["artex-git"] {
		return false
	}
	var executable *syntax.Stmt
	for _, st := range f.Stmts {
		if _, ok := st.Cmd.(*syntax.FuncDecl); ok {
			continue
		}
		if executable != nil {
			return false
		}
		executable = st
	}
	if executable == nil || executable.Background || executable.Coprocess || executable.Disown || executable.Negated {
		return false
	}
	validCommand := true
	syntax.Walk(executable.Cmd, func(n syntax.Node) bool {
		switch n.(type) {
		case *syntax.CmdSubst, *syntax.ProcSubst:
			validCommand = false
			return false
		case *syntax.BinaryCmd:
			if b := n.(*syntax.BinaryCmd); b.Op != syntax.Pipe && b.Op != syntax.PipeAll {
				validCommand = false
				return false
			}
		}
		return validCommand
	})
	if !validCommand {
		return false
	}
	found := false
	syntax.Walk(executable.Cmd, func(n syntax.Node) bool {
		call, ok := n.(*syntax.CallExpr)
		if !ok {
			return true
		}
		argv := callArgv(call)
		if len(argv) == 0 {
			return true
		}
		prog := filepath.Base(argv[0])
		switch prog {
		case "git", "artex-git":
			found = true
			return true
		case "cat":
			return true
		default:
			found = false
			return false
		}
	})
	return found
}

// IncidentsForCommand returns wrapper incidents in result only when command is
// git. Any other command can print the same bytes; those are not incidents.
// result is either the raw tool output or the JSON string the post-tool hook
// receives.
func IncidentsForCommand(command string, result []byte) []Incident {
	if !RunsGit(command) {
		return nil
	}
	if len(result) > 0 && result[0] == '"' {
		var text string
		if err := json.Unmarshal(result, &text); err == nil {
			result = []byte(text)
		}
	}
	return parseIncidentLines(result)
}

func parseIncidentLines(raw []byte) []Incident {
	var out []Incident
	for _, line := range bytes.Split(raw, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if !bytes.HasPrefix(line, []byte(Sentinel)) {
			continue
		}
		payload := bytes.TrimSpace(line[len(Sentinel):])
		var inc Incident
		if err := json.Unmarshal(payload, &inc); err != nil || inc.Reason != "git_config_neutralized" {
			continue
		}
		out = append(out, inc)
	}
	return out
}
