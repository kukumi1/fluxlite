package service

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/kukumi1/fluxlite/internal/agenthub"
	"github.com/kukumi1/fluxlite/internal/model"
)

func TestAgentReadingsOutrankSSHSamples(t *testing.T) {
	ctx := context.Background()
	st, svc := newTestLookup(t)
	node := seedNode(t, st, "edge")
	if err := st.PutNodeAgent(ctx, node.ID, hashAgentToken("token")); err != nil {
		t.Fatal(err)
	}

	cpu, badLoad := 42.0, -3.0
	// The agent's clock is a year off; the panel's clock dates the reading.
	svc.agentMetrics(node.ID, &model.NodeMetrics{CPUPercent: &cpu, Load1: &badLoad, CollectedAt: time.Now().AddDate(1, 0, 0)})
	stored := func() *model.NodeMetrics {
		t.Helper()
		all, err := st.ListNodeMetrics(ctx)
		if err != nil {
			t.Fatal(err)
		}
		m := all[node.ID]
		if m == nil || m.CPUPercent == nil {
			t.Fatal("no reading stored")
		}
		return m
	}
	m := stored()
	if *m.CPUPercent != 42 || m.Source != model.MetricsAgent || m.Load1 != nil {
		t.Fatalf("agent reading = %v from %q, load %v", *m.CPUPercent, m.Source, m.Load1)
	}
	if d := time.Since(m.CollectedAt); d < 0 || d > time.Minute {
		t.Fatalf("reading dated by the agent's clock: %s", m.CollectedAt)
	}

	ssh := func() *model.NodeMetrics {
		one := 1.0
		return &model.NodeMetrics{CPUPercent: &one, Source: model.MetricsSSH}
	}
	if err := svc.storeMetrics(ctx, node, ssh()); err != nil {
		t.Fatal(err)
	}
	if m := stored(); *m.CPUPercent != 42 {
		t.Fatal("an SSH sample replaced a fresh agent reading")
	}

	if err := st.DeleteNodeAgent(ctx, node.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.storeMetrics(ctx, node, ssh()); err != nil {
		t.Fatal(err)
	}
	if m := stored(); *m.CPUPercent != 1 || m.Source != model.MetricsSSH {
		t.Fatal("SSH sampling did not resume once the agent was gone")
	}
}

func TestAgentTokens(t *testing.T) {
	ctx := context.Background()
	st, svc := newTestLookup(t)
	node := seedNode(t, st, "edge")
	for _, token := range []string{"", "never-issued"} {
		if _, err := svc.agentNode(ctx, token); !errors.Is(err, agenthub.ErrUnknownAgent) {
			t.Fatalf("token %q: %v", token, err)
		}
	}
	if err := st.PutNodeAgent(ctx, node.ID, hashAgentToken("old")); err != nil {
		t.Fatal(err)
	}
	if err := st.PutNodeAgent(ctx, node.ID, hashAgentToken("new")); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.agentNode(ctx, "old"); !errors.Is(err, agenthub.ErrUnknownAgent) {
		t.Fatalf("a reinstall left the old token working: %v", err)
	}
	if id, err := svc.agentNode(ctx, "new"); err != nil || id != node.ID {
		t.Fatalf("new token: %d %v", id, err)
	}
}

func TestAgentUnitsForEachInitSystem(t *testing.T) {
	shell := "sh"
	if runtime.GOOS == "windows" {
		shell = "C:/Program Files/Git/bin/bash.exe"
		if _, err := os.Stat(shell); err != nil {
			t.Skip("POSIX shell unavailable")
		}
	} else if _, err := exec.LookPath(shell); err != nil {
		t.Skip("POSIX shell unavailable")
	}
	for _, init := range []model.InitSystem{model.InitSystemd, model.InitOpenRC} {
		path, unit, start, err := agentUnit(init)
		if err != nil || path == "" || !strings.Contains(unit, agentBinaryPath) || !strings.Contains(unit, agentConfigPath) {
			t.Fatalf("%s unit: %q %q %v", init, path, unit, err)
		}
		removal, err := agentRemoval(init)
		if err != nil || !strings.Contains(removal, "rm -f "+agentBinaryPath+" "+agentConfigPath) {
			t.Fatalf("%s removal: %q %v", init, removal, err)
		}
		for _, cmd := range []string{start, removal} {
			if out, err := exec.Command(shell, "-n", "-c", cmd).CombinedOutput(); err != nil {
				t.Fatalf("%s command does not parse: %v: %s", init, err, out)
			}
		}
	}
	if _, _, _, err := agentUnit(model.InitUnknown); err == nil {
		t.Fatal("unit for an unknown init system")
	}
	if _, err := agentRemoval(model.InitUnknown); err == nil {
		t.Fatal("removal for an unknown init system")
	}
}
