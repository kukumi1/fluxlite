// Package agentaudit is the agent's side of the traffic audit: it does on the
// node what the panel's audit shell script does over SSH — find the sing-box
// and xray processes with their configs and logs, and read those logs from
// the panel's cursors — without spawning a process per step. Its output is the same facts
// the script prints; the panel parses and keeps state for both alike.
package agentaudit

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/kukumi1/fluxlite/internal/agentproto"
)

const (
	// journalTail keeps the newest lines of a journal read, like the script's
	// tail: a backlog beyond it is skipped rather than held in memory.
	journalTail    = 5000
	journalTimeout = 8 * time.Second
	// managedLogDir is the only place a log is ever emptied: the panel's own
	// nodes log there, and nothing but the audit reads those logs. The panel
	// only asks for it there too; the agent does not take that on trust.
	managedLogDir = "/var/lib/fluxlite-singbox/"
)

// Reader runs audit rounds. Both fields are replaceable in tests.
type Reader struct {
	// ProcDir is the proc filesystem.
	ProcDir string
	// TruncatableDir is the directory whose logs may be emptied.
	TruncatableDir string
}

// New returns a reader of the machine's own processes.
func New() *Reader { return &Reader{ProcDir: "/proc", TruncatableDir: managedLogDir} }

// Run performs one round.
func (r *Reader) Run(ctx context.Context, req agentproto.AuditRequest) *agentproto.AuditReport {
	rep := &agentproto.AuditReport{
		Procs:    r.discover(req.ConfigLimit),
		Files:    make(map[string]agentproto.AuditFile, len(req.Files)),
		Journals: make(map[string]agentproto.AuditJournal, len(req.Journals)),
	}
	for _, f := range req.Files {
		rep.Files[f.ID] = r.readFile(f, req.ReadLimit)
	}
	for _, j := range req.Journals {
		rep.Journals[j.ID] = readJournal(ctx, j)
	}
	return rep
}

func (r *Reader) discover(configLimit int) []agentproto.AuditProc {
	entries, err := os.ReadDir(r.ProcDir)
	if err != nil {
		return nil
	}
	var procs []agentproto.AuditProc
	for _, e := range entries {
		if !isPID(e.Name()) {
			continue
		}
		dir := filepath.Join(r.ProcDir, e.Name())
		comm, err := os.ReadFile(filepath.Join(dir, "comm"))
		if err != nil {
			continue
		}
		kind, ok := processKind(strings.TrimSpace(string(comm)))
		if !ok {
			continue
		}
		cmdline, err := os.ReadFile(filepath.Join(dir, "cmdline"))
		if err != nil {
			continue
		}
		procs = append(procs, inspect(dir, e.Name(), kind, cmdline, configLimit))
	}
	return procs
}

// processKind tells the audited cores apart by process name. 3x-ui runs xray
// as bin/xray-linux-<arch>, which the kernel's 15-byte comm cuts short.
func processKind(comm string) (string, bool) {
	switch {
	case comm == "sing-box":
		return "", true
	case comm == "xray", strings.HasPrefix(comm, "xray-linux-"):
		return agentproto.KindXray, true
	}
	return "", false
}

func isPID(name string) bool {
	if name == "" {
		return false
	}
	for _, c := range name {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func inspect(dir, pid, kind string, cmdline []byte, configLimit int) agentproto.AuditProc {
	p := agentproto.AuditProc{Kind: kind, PID: pid}
	p.Cwd, _ = os.Readlink(filepath.Join(dir, "cwd"))
	p.Exe, _ = os.Readlink(filepath.Join(dir, "exe"))
	if cg, err := os.ReadFile(filepath.Join(dir, "cgroup")); err == nil {
		p.Cgroup = strings.Split(strings.TrimRight(string(cg), "\n"), "\n")
	}
	p.Stderr, _ = os.Readlink(filepath.Join(dir, "fd", "2"))
	p.StderrFile = p.Stderr != "" && isRegular(p.Stderr)

	file := func(fromDir bool, name string) {
		full := resolve(p.Cwd, name)
		if !fromDir {
			p.Args = append(p.Args, agentproto.AuditConfigArg{Path: full})
		}
		if !isRegular(full) {
			p.Missing = append(p.Missing, full)
			return
		}
		data, _ := readFrom(full, 0, configLimit)
		p.Configs = append(p.Configs, agentproto.AuditConfig{Path: full, FromDir: fromDir, Data: string(data)})
	}
	directory := func(name string) {
		full := resolve(p.Cwd, name)
		p.Args = append(p.Args, agentproto.AuditConfigArg{Dir: true, Path: full})
		matches, _ := filepath.Glob(filepath.Join(full, "*.json"))
		for _, m := range matches {
			if isRegular(m) {
				file(true, m)
			}
		}
	}

	fileFlag, dirFlag := configFlags(kind)
	args := strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00")
	named := false
	for i := 0; i < len(args); i++ {
		flag, value, inline := strings.Cut(args[i], "=")
		if !inline && i+1 < len(args) {
			value = args[i+1]
		}
		if value == "" {
			continue
		}
		switch {
		case fileFlag[flag]:
			file(false, value)
		case dirFlag[flag]:
			directory(value)
		default:
			continue
		}
		named = true
		if !inline {
			i++
		}
	}
	if !named {
		file(false, "config.json")
	}
	return p
}

// configFlags are the flags naming a process's config files and directories.
// Go's flag package, which xray uses, takes one dash or two alike.
func configFlags(kind string) (files, dirs map[string]bool) {
	if kind == agentproto.KindXray {
		return map[string]bool{"-c": true, "-config": true, "--config": true},
			map[string]bool{"-confdir": true, "--confdir": true}
	}
	return map[string]bool{"-c": true, "--config": true},
		map[string]bool{"-C": true, "--config-directory": true}
}

// resolve makes a command-line path absolute the way the process saw it:
// relative to its working directory.
func resolve(cwd, name string) string {
	if path.IsAbs(name) {
		return name
	}
	return path.Join(cwd, name)
}

func isRegular(name string) bool {
	fi, err := os.Stat(name)
	return err == nil && fi.Mode().IsRegular()
}

// readFrom returns up to limit bytes of a file from offset on.
func readFrom(name string, offset int64, limit int) ([]byte, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return nil, err
		}
	}
	return io.ReadAll(io.LimitReader(f, int64(limit)))
}

// readFile reads one log from its cursor. Like the script, a file replaced or
// shortened since the cursor is read from its start.
func (r *Reader) readFile(req agentproto.AuditFileRead, limit int) agentproto.AuditFile {
	if req.Truncate && req.Cursor != nil && r.TruncatableDir != "" && strings.HasPrefix(path.Clean(req.Path), r.TruncatableDir) {
		if ino, size, err := stat(req.Path); err == nil && ino == req.Cursor.Inode && size == req.Cursor.Offset {
			// A failed truncation only means the file keeps growing; the
			// read below still advances from the cursor.
			_ = os.Truncate(req.Path, 0)
		}
	}
	ino, size, err := stat(req.Path)
	if err != nil {
		return agentproto.AuditFile{}
	}
	out := agentproto.AuditFile{Exists: true, Inode: ino, Size: size}
	if req.Cursor == nil {
		return out
	}
	var from int64
	if ino == req.Cursor.Inode && size >= req.Cursor.Offset {
		from = req.Cursor.Offset
	}
	data, _ := readFrom(req.Path, from, limit)
	out.Data = string(data)
	return out
}

// readJournal reads a unit's journal after the cursor, or only learns the
// current cursor when there is none.
func readJournal(ctx context.Context, req agentproto.AuditJournalRead) agentproto.AuditJournal {
	ctx, cancel := context.WithTimeout(ctx, journalTimeout)
	defer cancel()
	after := []string{"-n", "1"}
	if req.Cursor != "" {
		after = []string{"--after-cursor=" + req.Cursor}
	}
	args := append([]string{"-u", req.Unit}, after...)
	args = append(args, "-o", "short-iso-precise", "--show-cursor", "--no-pager")
	cmd := exec.CommandContext(ctx, "journalctl", args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return agentproto.AuditJournal{RC: 127}
	}
	if err := cmd.Start(); err != nil {
		return agentproto.AuditJournal{RC: 127}
	}
	lines := tailLines(stdout, journalTail)
	out := agentproto.AuditJournal{}
	if err := cmd.Wait(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() > 0 {
			out.RC = exit.ExitCode()
		} else {
			out.RC = 1
		}
		return out
	}
	for _, line := range lines {
		if c, ok := strings.CutPrefix(line, "-- cursor: "); ok {
			out.Cursor = strings.TrimSpace(c)
		} else if line != "" {
			out.Lines = append(out.Lines, line)
		}
	}
	return out
}

// tailLines keeps the last n lines of r without holding the rest.
func tailLines(r io.Reader, n int) []string {
	ring := make([]string, 0, min(n, 256))
	start := 0
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := string(bytes.Clone(sc.Bytes()))
		if len(ring) < n {
			ring = append(ring, line)
			continue
		}
		ring[start] = line
		start = (start + 1) % n
	}
	// A line over the scanner's limit ends the read early; draining keeps
	// journalctl from blocking on a full pipe until its timeout.
	_, _ = io.Copy(io.Discard, r)
	return append(ring[start:], ring[:start]...)
}
