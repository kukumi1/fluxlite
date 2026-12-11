package agentaudit

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/kukumi1/fluxlite/internal/agentproto"
)

// 面板让截断的文件只要不在节点日志目录下，agent 就不动它：面板被误配或被冒充
// 时，用户自建 sing-box 的日志不能被清空。
func TestTruncatesOnlyInsideTheManagedDirectory(t *testing.T) {
	managed := filepath.ToSlash(t.TempDir())
	other := filepath.ToSlash(t.TempDir())
	r := &Reader{ProcDir: t.TempDir(), TruncatableDir: managed + "/"}

	for _, tc := range []struct {
		dir   string
		empty bool
	}{{managed, true}, {other, false}} {
		p := tc.dir + "/sb.log"
		if err := os.WriteFile(p, []byte("line\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		first := r.Run(context.Background(), agentproto.AuditRequest{ReadLimit: 1 << 10,
			Files: []agentproto.AuditFileRead{{ID: "x", Path: p}}}).Files["x"]
		if !first.Exists || first.Size != 5 || first.Data != "" {
			t.Fatalf("首次读取只报文件末尾: %+v", first)
		}
		r.Run(context.Background(), agentproto.AuditRequest{ReadLimit: 1 << 10,
			Files: []agentproto.AuditFileRead{{ID: "x", Path: p, Truncate: true,
				Cursor: &agentproto.AuditFileCursor{Inode: first.Inode, Offset: first.Size}}}})
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if got := fi.Size() == 0; got != tc.empty {
			t.Errorf("%s: 截断=%v，应为 %v", tc.dir, got, tc.empty)
		}
	}
}

// 文件在游标之后又写了内容就不截断：那部分还没读过。
func TestKeepsALogThatGrewPastTheCursor(t *testing.T) {
	dir := filepath.ToSlash(t.TempDir())
	r := &Reader{ProcDir: t.TempDir(), TruncatableDir: dir + "/"}
	p := dir + "/sb.log"
	if err := os.WriteFile(p, []byte("read\nunread\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ino, _, err := stat(p)
	if err != nil {
		t.Fatal(err)
	}
	got := r.Run(context.Background(), agentproto.AuditRequest{ReadLimit: 1 << 10,
		Files: []agentproto.AuditFileRead{{ID: "x", Path: p, Truncate: true,
			Cursor: &agentproto.AuditFileCursor{Inode: ino, Offset: 5}}}}).Files["x"]
	if got.Data != "unread\n" || got.Size != 12 {
		t.Fatalf("应保留并读出游标后的内容: %+v", got)
	}
}

func TestReadLimitCapsOneRound(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sb.log")
	if err := os.WriteFile(p, []byte(strings.Repeat("x", 100)), 0o644); err != nil {
		t.Fatal(err)
	}
	ino, _, _ := stat(p)
	got := New().readFile(agentproto.AuditFileRead{Path: p, Cursor: &agentproto.AuditFileCursor{Inode: ino, Offset: 10}}, 30)
	if len(got.Data) != 30 || got.Size != 100 {
		t.Fatalf("一轮最多读 30 字节: %d %+v", len(got.Data), got)
	}
}

func TestTailLinesKeepsTheNewest(t *testing.T) {
	var b strings.Builder
	for i := range 12 {
		b.WriteString(strconv.Itoa(i) + "\n")
	}
	if got, want := tailLines(strings.NewReader(b.String()), 5), []string{"7", "8", "9", "10", "11"}; !slices.Equal(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	if got := tailLines(strings.NewReader("a\nb\n"), 5); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("不足 n 行时原样返回: %v", got)
	}
}
