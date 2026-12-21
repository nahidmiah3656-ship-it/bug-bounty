package agent

import (
	"context"
	"testing"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/gitpolicy"
	"github.com/Autumn-27/artex/intercept"
	"github.com/Autumn-27/artex/sandbox"
)

func TestSandboxGitIncidentUsesSeparateStderr(t *testing.T) {
	line := gitpolicy.NewIncident([]string{"core.fsmonitor"}, false).Line()
	var got []db.Activity
	ctx := intercept.WithTaskContext(context.Background(), "1", "worker", func(a db.Activity) {
		got = append(got, a)
	})
	argv := []string{"bash", "-c", "git status"}

	resp := sandbox.ExecResponse{Stdout: line + "\n"}
	recordSandboxGitIncidents(ctx, argv, resp.Stderr)
	if len(got) != 0 {
		t.Fatalf("stdout text produced a wrapper incident: %+v", got)
	}

	resp.Stderr = line + "\n"
	recordSandboxGitIncidents(ctx, argv, resp.Stderr)
	if len(got) != 1 || got[0].Kind != "runtime_incident" || got[0].Summary == "" {
		t.Fatalf("separate wrapper stderr incident = %+v", got)
	}
}
