package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/BlackVS/aicrew/internal/agent"
	"github.com/BlackVS/aicrew/internal/service"
)

// The service step after a refused read of the team's projects, with the
// report that internal/agent's TestJoinWithTheTeamsProjectsRefused gets from
// Join: exit 1, no service is installed, and one that is there is left as it
// is, whether it runs or a person stopped it. The rerun, whose step
// completes, takes the service step as every join does.
func TestJoinsServiceAfterRefusedProjects(t *testing.T) {
	ctx := context.Background()
	for _, before := range []string{"not installed", "running", "stopped by a person"} {
		t.Run(before, func(t *testing.T) {
			f := useFakeServices(t)
			home := turnsHome(t, "sol", agent.WakeTurns)
			name := service.Name(home, "sol")
			var out, errb bytes.Buffer
			run := func(verb string) {
				t.Helper()
				if code := serviceCmd(ctx, []string{verb, "--home", home}, &out, &errb, pathEnv); code != exitOK {
					t.Fatalf("service %s: exit %d, %s", verb, code, errb.String())
				}
			}
			if before != "not installed" {
				run("install")
			}
			if before == "stopped by a person" {
				run("stop")
			}
			// A later release's service definition would differ from this one.
			was, installed := f.installed[name]
			if installed {
				was.Exe = "/opt/older/aicrew-agent"
				f.installed[name] = was
			}
			_, ran := f.running[name]

			rep := agent.JoinReport{Status: agent.JoinBlocked, Reason: agent.NameNotEnsured, Home: home, Next: agent.ServiceCommand(home),
				Instruction: "the hub name was not ensured: aicrewd refused the read of the team's projects after join's entry: role_forbidden"}
			defer func(old func(context.Context, agent.JoinOptions, agent.JoinDeps) (agent.JoinReport, error)) {
				runJoin = old
			}(runJoin)
			runJoin = func(context.Context, agent.JoinOptions, agent.JoinDeps) (agent.JoinReport, error) { return rep, nil }
			steps := 0
			install := func(ctx context.Context, home string) (service.Status, error) {
				steps++
				return realInstallService(pathEnv)(ctx, home)
			}
			joins := func() (int, string) {
				out.Reset()
				code := join(ctx, []string{"--home", home}, false, &out, &errb, agent.JoinDeps{}, install)
				return code, out.String()
			}

			code, said := joins()
			if code != exitFailed || steps != 0 || !strings.HasPrefix(said, "status: blocked\nreason: name_not_ensured\n") ||
				!strings.Contains(said, "read of the team's projects after join's entry: role_forbidden") || strings.Contains(said, "service") {
				t.Fatalf("exit %d after %d service steps:\n%s", code, steps, said)
			}
			now, still := f.installed[name]
			if _, runs := f.running[name]; still != installed || runs != ran || now.Exe != was.Exe || now.Held != was.Held {
				t.Fatalf("the service changed: %+v, running %v; before %+v, %v", now, runs, was, ran)
			}

			rep = agent.JoinReport{Status: agent.JoinReady, Home: home, Next: agent.ServiceCommand(home)}
			code, said = joins()
			_, runs := f.running[name]
			if code != exitOK || steps != 1 || runs != (before != "stopped by a person") || f.installed[name].Exe != "/opt/bin/aicrew-agent" ||
				!strings.Contains(said, "service "+name+": ") {
				t.Fatalf("the rerun: exit %d after %d service steps, running %v, %+v:\n%s", code, steps, runs, f.installed[name], said)
			}
		})
	}
}
