package store

import (
	"bytes"
	"errors"
	"testing"
	"time"
)

func TestUpdatePendingEnrollToken(t *testing.T) {
	ctx := t.Context()
	st := openTemp(t)
	node := seedNode(t, st)
	tok := &EnrollToken{Token: "pending", PrivateKey: []byte("sealed"), AuthorizedKey: "public", ExpiresAt: time.Now().Add(time.Hour)}
	if err := st.CreateEnrollToken(ctx, tok); err != nil {
		t.Fatal(err)
	}
	u := PendingEnrollUpdate{Name: "edited", Host: "host", SSHPort: 2222, SSHUser: "ops",
		PortStart: 12345, PortEnd: 54321, ViaNodeID: &node.ID, SkipUDPProbe: true}
	if err := st.UpdatePendingEnrollToken(ctx, tok.Token, u); err != nil {
		t.Fatal(err)
	}
	got, err := st.EnrollTokenByValue(ctx, tok.Token)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != u.Name || got.Host != u.Host || got.SSHPort != u.SSHPort || got.SSHUser != u.SSHUser ||
		got.PortStart != u.PortStart || got.PortEnd != u.PortEnd || got.ViaNodeID == nil || *got.ViaNodeID != node.ID ||
		!got.SkipUDPProbe || !got.ExpiresAt.Equal(tok.ExpiresAt) || !got.CreatedAt.Equal(tok.CreatedAt) ||
		!bytes.Equal(got.PrivateKey, tok.PrivateKey) || got.AuthorizedKey != tok.AuthorizedKey {
		t.Fatal("pending update did not preserve ticket identity or apply the new configuration")
	}
	if err := st.MarkEnrollTokenUsed(ctx, tok.Token, node.ID); err != nil {
		t.Fatal(err)
	}
	expired := *tok
	expired.Token, expired.ExpiresAt = "expired", time.Now().Add(-time.Minute)
	if err := st.CreateEnrollToken(ctx, &expired); err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{"missing", expired.Token, tok.Token} {
		if err := st.UpdatePendingEnrollToken(ctx, token, u); !errors.Is(err, ErrNotFound) {
			t.Errorf("updating %q: %v", token, err)
		}
	}
	if err := st.PurgeExpiredEnrollTokens(ctx); err != nil {
		t.Fatal(err)
	}
	spent, err := st.EnrollTokenByValue(ctx, tok.Token)
	if err != nil || spent.UsedAt == nil || spent.NodeID == nil || *spent.NodeID != node.ID ||
		len(spent.PrivateKey) != 0 || spent.AuthorizedKey != "" {
		t.Fatalf("expected completion status without stored keys: %v", err)
	}
}
