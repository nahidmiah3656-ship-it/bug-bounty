package sandbox

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Autumn-27/artex/gitpolicy"
)

func TestDockerGitPreflightUsesSupervisorResponse(t *testing.T) {
	want := []gitpolicy.Incident{{Reason: "git_config_neutralized", Keys: []string{"core.fsmonitor"}}}
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /containers/worker/exec":
			var spec struct {
				Cmd []string `json:"Cmd"`
			}
			if err := json.NewDecoder(r.Body).Decode(&spec); err != nil {
				t.Errorf("decode exec request: %v", err)
			}
			if len(spec.Cmd) < 5 || spec.Cmd[0] != "/usr/local/bin/artex-exec-wrap" || spec.Cmd[1] != "--git-preflight" || spec.Cmd[2] != "--" || spec.Cmd[3] != "git" {
				t.Errorf("preflight command = %q", spec.Cmd)
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"Id": "preflight-1"})
		case "POST /exec/preflight-1/start":
			payload, _ := json.Marshal(want)
			frame := make([]byte, 8+len(payload))
			frame[0] = 1
			binary.BigEndian.PutUint32(frame[4:8], uint32(len(payload)))
			copy(frame[8:], payload)
			_, _ = w.Write(frame)
		case "GET /exec/preflight-1/json":
			_, _ = w.Write([]byte(`{"ExitCode":0,"Running":false}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer fake.Close()

	b := NewDockerBackend(DockerConfig{})
	transport := b.http.Transport.(*http.Transport)
	transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, "tcp", fake.Listener.Addr().String())
	}
	t.Cleanup(transport.CloseIdleConnections)

	got, code, stderr, err := b.gitPreflight(context.Background(), "worker", ExecRequest{Workdir: "/workspace", Argv: []string{"git", "status"}})
	if err != nil || code != 0 || stderr != "" {
		t.Fatalf("gitPreflight = (%+v, %d, %q, %v)", got, code, stderr, err)
	}
	if len(got) != 1 || got[0].Reason != want[0].Reason || len(got[0].Keys) != 1 || got[0].Keys[0] != want[0].Keys[0] {
		t.Fatalf("git preflight incidents = %+v, want %+v", got, want)
	}
}
