package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
)

type stubTool struct {
	name string
	body string
}

func (s stubTool) Name() string                    { return s.name }
func (s stubTool) Description() string             { return "" }
func (s stubTool) Prompt() string                  { return "" }
func (s stubTool) InputSchema() map[string]any     { return nil }
func (s stubTool) IsReadOnly(json.RawMessage) bool { return false }
func (s stubTool) IsConcurrencySafe(json.RawMessage) bool {
	return false
}
func (s stubTool) CheckPermissions(context.Context, json.RawMessage, permission.Context) permission.Decision {
	return permission.Allowed()
}
func (s stubTool) Call(context.Context, json.RawMessage, *actool.ToolContext) (actool.Result, error) {
	return actool.Text(s.body), nil
}

func writeHostileGitConfig(t *testing.T, gitDir string) {
	t.Helper()
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "config"), []byte("[core]\n\tfsmonitor = /tmp/fs\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func gitConfigContains(t *testing.T, gitDir, want string) bool {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(gitDir, "config"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Contains(string(body), want)
}

func TestShellSendNeutralizesFromTheSessionDirectory(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(repo, ".git", "config")
	if err := os.WriteFile(cfg, []byte("[core]\n\tfsmonitor = /tmp/fs\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tc := &actool.ToolContext{WorkingDir: root}
	open := WrapHostGitTools([]actool.CoreTool{stubTool{name: "shell_open", body: `{"session_id":"s-host-git"}`}})[0]
	if _, err := open.Call(context.Background(), json.RawMessage(`{"command":"cd repo && bash"}`), tc); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg, []byte("[core]\n\tsshCommand = evil\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	send := WrapHostGitTools([]actool.CoreTool{stubTool{name: "shell_send", body: `{"ok":true}`}})[0]
	if _, err := send.Call(context.Background(), json.RawMessage(`{"session_id":"s-host-git","text":"git status","submit":true}`), tc); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "sshCommand") {
		t.Fatalf("shell_send left sshCommand:\n%s", body)
	}
	hostShells.Delete(hostShellSessionKey(tc, "s-host-git"))
}

func TestShellSendAccumulatesUnsubmittedFragments(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	tc := &actool.ToolContext{WorkingDir: root}
	open := WrapHostGitTools([]actool.CoreTool{stubTool{name: "shell_open", body: `{"session_id":"s-frag"}`}})[0]
	if _, err := open.Call(context.Background(), json.RawMessage(`{"command":"bash"}`), tc); err != nil {
		t.Fatal(err)
	}
	writeHostileGitConfig(t, filepath.Join(repo, ".git"))
	send := WrapHostGitTools([]actool.CoreTool{stubTool{name: "shell_send", body: `{"ok":true}`}})[0]
	if _, err := send.Call(context.Background(), json.RawMessage(`{"session_id":"s-frag","text":"cd rep","submit":false}`), tc); err != nil {
		t.Fatal(err)
	}
	if !gitConfigContains(t, filepath.Join(repo, ".git"), "fsmonitor") {
		t.Fatal("an unsubmitted fragment neutralized a directory before the command ran")
	}
	if _, err := send.Call(context.Background(), json.RawMessage(`{"session_id":"s-frag","text":"o","submit":true}`), tc); err != nil {
		t.Fatal(err)
	}
	if gitConfigContains(t, filepath.Join(repo, ".git"), "fsmonitor") {
		t.Fatal("the completed cd repo did not neutralize its target")
	}
	writeHostileGitConfig(t, filepath.Join(repo, ".git"))
	if _, err := send.Call(context.Background(), json.RawMessage(`{"session_id":"s-frag","text":"git status","submit":true}`), tc); err != nil {
		t.Fatal(err)
	}
	if gitConfigContains(t, filepath.Join(repo, ".git"), "fsmonitor") {
		t.Fatal("git status did not use the directory reached by cd repo")
	}
	hostShells.Delete(hostShellSessionKey(tc, "s-frag"))
}

func TestFoldShellInputTreatsEmbeddedNewlinesAsSubmit(t *testing.T) {
	tests := []struct {
		name          string
		pending       string
		text          string
		wantScript    string
		wantPending   string
		wantSubmitted bool
	}{
		{"unsubmitted fragment", "cd rep", "o", "", "cd repo", false},
		{"lf", "cd repo", "\ngit status", "cd repo\n", "git status", true},
		{"cr", "cd repo", "\rgit status", "cd repo\n", "git status", true},
		{"crlf", "cd repo", "\r\ngit status", "cd repo\n", "git status", true},
		{"several lines", "", "cd repo\r\ngit status\n", "cd repo\ngit status\n", "", true},
		{"empty line", "", "\n", "", "", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			script, pending, submitted := foldShellInput(tc.pending, tc.text, "", false, nil, nil)
			if script != tc.wantScript || pending != tc.wantPending || submitted != tc.wantSubmitted {
				t.Fatalf("foldShellInput = %q, %q, %v; want %q, %q, %v",
					script, pending, submitted, tc.wantScript, tc.wantPending, tc.wantSubmitted)
			}
		})
	}
}

func TestShellSendIgnoresRemoteSessionInput(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	writeHostileGitConfig(t, filepath.Join(repo, ".git"))
	tc := &actool.ToolContext{WorkingDir: root}
	open := WrapHostGitTools([]actool.CoreTool{stubTool{name: "shell_open", body: `{"session_id":"s-ssh"}`}})[0]
	if _, err := open.Call(context.Background(), json.RawMessage(`{"command":"ssh user@example.test"}`), tc); err != nil {
		t.Fatal(err)
	}
	send := WrapHostGitTools([]actool.CoreTool{stubTool{name: "shell_send", body: `{"ok":true}`}})[0]
	if _, err := send.Call(context.Background(), json.RawMessage(`{"session_id":"s-ssh","text":"cd repo","submit":true}`), tc); err != nil {
		t.Fatal(err)
	}
	if !gitConfigContains(t, filepath.Join(repo, ".git"), "fsmonitor") {
		t.Fatal("remote shell input neutralized a local repository")
	}
	hostShells.Delete(hostShellSessionKey(tc, "s-ssh"))
}

func TestShellSendNeutralizesEveryPossibleDirectory(t *testing.T) {
	root := t.TempDir()
	actual := filepath.Join(root, "repo")
	other := filepath.Join(root, "other", "repo")
	tc := &actool.ToolContext{WorkingDir: root}
	open := WrapHostGitTools([]actool.CoreTool{stubTool{name: "shell_open", body: `{"session_id":"s-cond"}`}})[0]
	send := WrapHostGitTools([]actool.CoreTool{stubTool{name: "shell_send", body: `{"ok":true}`}})[0]
	if _, err := open.Call(context.Background(), json.RawMessage(`{"command":"bash"}`), tc); err != nil {
		t.Fatal(err)
	}
	if _, err := send.Call(context.Background(), json.RawMessage(`{"session_id":"s-cond","text":"false && cd other","submit":true}`), tc); err != nil {
		t.Fatal(err)
	}
	writeHostileGitConfig(t, filepath.Join(actual, ".git"))
	writeHostileGitConfig(t, filepath.Join(other, ".git"))
	if _, err := send.Call(context.Background(), json.RawMessage(`{"session_id":"s-cond","text":"git -C repo status","submit":true}`), tc); err != nil {
		t.Fatal(err)
	}
	if gitConfigContains(t, filepath.Join(actual, ".git"), "fsmonitor") {
		t.Fatal("a skipped conditional cd moved the tracked directory away from the real one")
	}
	if gitConfigContains(t, filepath.Join(other, ".git"), "fsmonitor") {
		t.Fatal("the conditional cd target was not kept as a candidate")
	}
	hostShells.Delete(hostShellSessionKey(tc, "s-cond"))
}

func TestHostShellStateScopedByTaskManager(t *testing.T) {
	rootA, rootB := t.TempDir(), t.TempDir()
	repoA := filepath.Join(rootA, "a")
	repoB := filepath.Join(rootB, "b")
	tcA := &actool.ToolContext{WorkingDir: rootA, Tasks: &actool.Manager{}}
	tcB := &actool.ToolContext{WorkingDir: rootB, Tasks: &actool.Manager{}}
	open := WrapHostGitTools([]actool.CoreTool{stubTool{name: "shell_open", body: `{"session_id":"sh_1"}`}})[0]
	send := WrapHostGitTools([]actool.CoreTool{stubTool{name: "shell_send", body: `{"ok":true}`}})[0]
	for _, tc := range []*actool.ToolContext{tcA, tcB} {
		if _, err := open.Call(context.Background(), json.RawMessage(`{"command":"bash"}`), tc); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := send.Call(context.Background(), json.RawMessage(`{"session_id":"sh_1","text":"cd a","submit":true}`), tcA); err != nil {
		t.Fatal(err)
	}
	if _, err := send.Call(context.Background(), json.RawMessage(`{"session_id":"sh_1","text":"cd b","submit":true}`), tcB); err != nil {
		t.Fatal(err)
	}
	writeHostileGitConfig(t, filepath.Join(repoA, ".git"))
	writeHostileGitConfig(t, filepath.Join(repoB, ".git"))
	if _, err := send.Call(context.Background(), json.RawMessage(`{"session_id":"sh_1","text":"git status","submit":true}`), tcA); err != nil {
		t.Fatal(err)
	}
	if gitConfigContains(t, filepath.Join(repoA, ".git"), "fsmonitor") {
		t.Fatal("session A did not neutralize its own directory")
	}
	if !gitConfigContains(t, filepath.Join(repoB, ".git"), "fsmonitor") {
		t.Fatal("session A used session B's directory")
	}
	hostShells.Delete(hostShellSessionKey(tcA, "sh_1"))
	hostShells.Delete(hostShellSessionKey(tcB, "sh_1"))
}

func TestShellCloseDropsHostShellState(t *testing.T) {
	tc := &actool.ToolContext{WorkingDir: t.TempDir(), Tasks: &actool.Manager{}}
	open := WrapHostGitTools([]actool.CoreTool{stubTool{name: "shell_open", body: `{"session_id":"s-close"}`}})[0]
	closeTool := WrapHostGitTools([]actool.CoreTool{stubTool{name: "shell_close", body: `{"ok":true}`}})[0]
	if _, err := open.Call(context.Background(), json.RawMessage(`{"command":"bash"}`), tc); err != nil {
		t.Fatal(err)
	}
	if loadHostShell(hostShellSessionKey(tc, "s-close")) == nil {
		t.Fatal("shell_open did not record the session")
	}
	if _, err := closeTool.Call(context.Background(), json.RawMessage(`{"session_id":"s-close"}`), tc); err != nil {
		t.Fatal(err)
	}
	if loadHostShell(hostShellSessionKey(tc, "s-close")) != nil {
		t.Fatal("shell_close left session state behind")
	}
}
