package sandbox

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/Autumn-27/artex/gitpolicy"
)

func TestDockerGitPreflightUsesSupervisorResponse(t *testing.T) {
	const workdir = "/workspace/i42"
	want := []gitpolicy.Incident{{Reason: "git_config_neutralized", Keys: []string{"core.fsmonitor"}}}
	var workdirReady atomic.Bool
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /containers/proxy/start", "POST /containers/worker/start":
			w.WriteHeader(http.StatusNotModified)
		case "POST /containers/worker/exec":
			var spec struct {
				Cmd        []string
				WorkingDir string
			}
			if err := json.NewDecoder(r.Body).Decode(&spec); err != nil {
				t.Errorf("decode exec request: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if slices.Contains(spec.Cmd, "mkdir") {
				if spec.WorkingDir != "/workspace" || spec.Cmd[len(spec.Cmd)-1] != "i42" {
					t.Errorf("working directory setup = %q in %q", spec.Cmd, spec.WorkingDir)
				}
				_ = json.NewEncoder(w).Encode(map[string]string{"Id": "workdir-1"})
				return
			}
			if !workdirReady.Load() {
				t.Error("Git preflight started before the working directory was prepared")
			}
			if spec.WorkingDir != workdir || len(spec.Cmd) < 5 || spec.Cmd[0] != "/usr/local/bin/artex-exec-wrap" ||
				spec.Cmd[1] != "--git-preflight" || spec.Cmd[2] != "--" || spec.Cmd[3] != "git" {
				t.Errorf("preflight command = %q in %q", spec.Cmd, spec.WorkingDir)
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"Id": "preflight-1"})
		case "POST /exec/workdir-1/start":
			w.WriteHeader(http.StatusOK)
		case "GET /exec/workdir-1/json":
			workdirReady.Store(true)
			_, _ = w.Write([]byte(`{"ExitCode":0,"Running":false}`))
		case "POST /exec/preflight-1/start":
			payload, _ := json.Marshal(want)
			frame := make([]byte, 8+len(payload))
			frame[0] = 1
			binary.BigEndian.PutUint32(frame[4:8], uint32(len(payload)))
			copy(frame[8:], payload)
			_, _ = w.Write(frame)
		case "GET /exec/preflight-1/json":
			_, _ = w.Write([]byte(`{"ExitCode":1,"Running":false}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer fake.Close()

	b := NewDockerBackend(DockerConfig{})
	b.tasks["t1"] = &taskContainers{
		taskID: "t1", workerID: "worker", proxyID: "proxy", proxyAddr: "192.0.2.1",
		scopeHash: scopeFingerprint(nil, nil, nil),
	}
	transport := b.http.Transport.(*http.Transport)
	transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, "tcp", fake.Listener.Addr().String())
	}
	t.Cleanup(transport.CloseIdleConnections)

	got, err := b.Exec(context.Background(), "t1", ExecRequest{Workdir: workdir, Argv: []string{"git", "status"}})
	if err != nil || got.ExitCode != 1 || got.Stderr != "" {
		t.Fatalf("Exec = (%+v, %v)", got, err)
	}
	if len(got.GitIncidents) != 1 || got.GitIncidents[0].Reason != want[0].Reason ||
		!slices.Equal(got.GitIncidents[0].Keys, want[0].Keys) {
		t.Fatalf("Git preflight incidents = %+v, want %+v", got.GitIncidents, want)
	}
}
