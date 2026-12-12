package service

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/kukumi1/fluxlite/internal/model"
	"github.com/kukumi1/fluxlite/internal/sshx"
	"github.com/kukumi1/fluxlite/internal/store"
)

type plainSecret struct{}

func (plainSecret) Open(sealed []byte) ([]byte, error) { return sealed, nil }

// 机器已经释放、连不上了：普通删除要很快说「连不上」，而不是卡到拨号超时再报个
// 看不懂的错；确认后强制删除只删面板记录，机器上的 agent 记录跟着没了。
func TestDeleteNodeThatIsGone(t *testing.T) {
	ctx := context.Background()
	st, svc := newTestLookup(t)
	svc.pool = sshx.NewPool(sshx.NewDialer(st, plainSecret{}, st, time.Second))

	// A port nothing listens on: the dial is refused at once.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	gone := &model.Node{Name: "Nmcloud-HK", Host: "127.0.0.1", SSHPort: port, SSHUser: "root",
		AuthType: model.AuthPassword, AuthSecret: []byte("x"), PortStart: 10000, PortEnd: 65535}
	if err := st.CreateNode(ctx, gone); err != nil {
		t.Fatal(err)
	}
	if err := st.PutNodeAgent(ctx, gone.ID, hashAgentToken("t")); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	err = svc.DeleteNode(ctx, gone.ID, false)
	if !errors.Is(err, ErrNodeUnreachable) {
		t.Fatalf("an unreachable machine must say so, got %v", err)
	}
	if time.Since(start) > nodeReachWait+time.Second {
		t.Fatalf("took %s to give up", time.Since(start))
	}
	if _, err := st.NodeByID(ctx, gone.ID); err != nil {
		t.Fatalf("without force the record stays: %v", err)
	}

	if err := svc.DeleteNode(ctx, gone.ID, true); err != nil {
		t.Fatalf("force delete: %v", err)
	}
	if _, err := st.NodeByID(ctx, gone.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("record still there: %v", err)
	}
	if _, err := st.NodeAgent(ctx, gone.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("agent record still there: %v", err)
	}
}

// 面板在这台机器上什么都没装：不用连机器，直接删。
func TestDeleteNodeWithNothingOnItNeedsNoConnection(t *testing.T) {
	ctx := context.Background()
	st, svc := newTestLookup(t)
	n := seedNode(t, st, "bare")
	if err := svc.DeleteNode(ctx, n.ID, false); err != nil {
		t.Fatalf("delete: %v", err)
	}
}
