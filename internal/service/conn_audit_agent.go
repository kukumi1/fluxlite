package service

import (
	"cmp"
	"context"
	"fmt"

	"github.com/kukumi1/fluxlite/internal/agentproto"
	"github.com/kukumi1/fluxlite/internal/audit"
	"github.com/kukumi1/fluxlite/internal/model"
)

// connAuditAgentReadLimit caps one log read through an agent. The agent runs
// under a 32 MB memory limit, so a backlog drains over more rounds instead.
const connAuditAgentReadLimit = 256 << 10

// readMachine is one machine's audit round: through its agent when one is
// connected, else over SSH. Both yield the same facts and advance the same
// cursors, so a machine can switch between them from one round to the next.
func (s *Service) readMachine(ctx context.Context, node *model.Node, cmd string, req agentproto.AuditRequest) (*auditOutput, error) {
	if s.agents != nil {
		if _, ok := s.agents.hub.Session(node.ID); ok {
			out, err := s.auditThroughAgent(ctx, node.ID, req)
			if err == nil {
				s.closeAuditClient(node.ID)
				return out, nil
			}
			s.log.Debug("traffic audit through agent failed; reading over SSH", "node", node.Name, "error", err)
		}
	}
	out, err := s.runAudit(ctx, node, cmd)
	if err != nil {
		return nil, err
	}
	return parseAuditOutput(out), nil
}

func (s *Service) auditThroughAgent(ctx context.Context, nodeID int64, req agentproto.AuditRequest) (*auditOutput, error) {
	ctx, cancel := context.WithTimeout(ctx, connAuditTimeout)
	defer cancel()
	res, err := s.agents.hub.Send(ctx, nodeID, agentproto.Command{Name: agentproto.CommandAudit, Audit: &req})
	if err != nil {
		return nil, err
	}
	if !res.OK || res.Audit == nil {
		return nil, fmt.Errorf("agent answered: %s", cmp.Or(res.Error, "no audit report"))
	}
	return outputFromReport(res.Audit), nil
}

// closeAuditClient drops the audit's SSH connection to a machine its agent
// now reads, so the machine is not left holding an idle session.
func (s *Service) closeAuditClient(nodeID int64) {
	a := s.audit
	a.mu.Lock()
	defer a.mu.Unlock()
	if m := a.machines[nodeID]; m != nil && m.client != nil {
		m.client.Close()
		m.client = nil
	}
}

// auditRequest is the agent's counterpart of auditCommand: every log found
// last round, from where its last read stopped. It runs under the audit lock.
func auditRequest(m *machineAudit) agentproto.AuditRequest {
	req := agentproto.AuditRequest{ConfigLimit: configReadLimit, ReadLimit: connAuditAgentReadLimit}
	for id, src := range m.sources {
		if src.unit != "" {
			req.Journals = append(req.Journals, agentproto.AuditJournalRead{ID: id, Unit: src.unit, Cursor: src.cursor})
			continue
		}
		f := agentproto.AuditFileRead{ID: id, Path: src.path}
		if cur := src.file; cur != nil {
			f.Cursor = &agentproto.AuditFileCursor{Inode: cur.inode, Offset: cur.offset}
			f.Truncate = cur.truncate && src.truncatable
		}
		req.Files = append(req.Files, f)
	}
	return req
}

// outputFromReport turns an agent's report into what parseAuditOutput makes
// of the script's output.
func outputFromReport(r *agentproto.AuditReport) *auditOutput {
	out := &auditOutput{
		discovered: true,
		files:      make(map[string]*fileChunk, len(r.Files)),
		journals:   make(map[string]*journalChunk, len(r.Journals)),
	}
	for _, p := range r.Procs {
		proc := &procReport{
			kind:     p.Kind,
			pid:      p.PID,
			cwd:      p.Cwd,
			exe:      p.Exe,
			cgroup:   p.Cgroup,
			stderr:   p.Stderr,
			stderrOK: p.StderrFile,
			missing:  p.Missing,
		}
		for _, c := range p.Configs {
			proc.configs = append(proc.configs, audit.ConfigFile{Path: c.Path, FromDir: c.FromDir, Data: []byte(c.Data)})
		}
		for _, a := range p.Args {
			proc.args = append(proc.args, configArg{dir: a.Dir, path: a.Path})
		}
		out.procs = append(out.procs, proc)
	}
	for id, f := range r.Files {
		out.files[id] = &fileChunk{stat: f.Exists, inode: f.Inode, size: f.Size, data: f.Data}
	}
	for id, j := range r.Journals {
		out.journals[id] = &journalChunk{lines: j.Lines, cursor: j.Cursor, rc: j.RC, rcSeen: true}
	}
	return out
}
