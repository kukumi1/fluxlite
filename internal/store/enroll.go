package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// EnrollToken is a one-shot credential that lets a machine register itself.
type EnrollToken struct {
	Token         string
	Name          string
	Host          string
	SSHPort       int
	SSHUser       string
	PortStart     int
	PortEnd       int
	ViaNodeID     *int64
	SkipUDPProbe  bool
	PrivateKey    []byte
	AuthorizedKey string
	ExpiresAt     time.Time
	UsedAt        *time.Time
	NodeID        *int64
	CreatedAt     time.Time

	// TargetNodeID names an existing node this ticket re-credentials rather
	// than a new one it creates. Reinstalling a machine changes its host key
	// and wipes the panel's key, and re-adding it by hand would orphan every
	// route that references it.
	TargetNodeID *int64
}

// Usable reports whether the token can still enroll a node.
func (t *EnrollToken) Usable(now time.Time) bool {
	return t.UsedAt == nil && now.Before(t.ExpiresAt)
}

// CreateEnrollToken stores a pending enrollment.
func (s *Store) CreateEnrollToken(ctx context.Context, t *EnrollToken) error {
	t.CreatedAt = time.Now().UTC()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO enroll_tokens (token, name, host, ssh_port, ssh_user,
			port_start, port_end, via_node_id, skip_udp_probe, private_key,
			authorized_key, expires_at, created_at, target_node_id)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		t.Token, t.Name, t.Host, t.SSHPort, t.SSHUser, t.PortStart, t.PortEnd,
		nullInt64(t.ViaNodeID), t.SkipUDPProbe, t.PrivateKey, t.AuthorizedKey,
		t.ExpiresAt.UTC(), t.CreatedAt, nullInt64(t.TargetNodeID))
	if err != nil {
		return fmt.Errorf("create enroll token: %w", err)
	}
	return nil
}

// PendingEnrollUpdate excludes the ticket's identity, target, keys and expiry.
type PendingEnrollUpdate struct {
	Name         string
	Host         string
	SSHPort      int
	SSHUser      string
	PortStart    int
	PortEnd      int
	ViaNodeID    *int64
	SkipUDPProbe bool
}

func (s *Store) UpdatePendingEnrollToken(ctx context.Context, token string, u PendingEnrollUpdate) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE enroll_tokens SET name=?, host=?, ssh_port=?, ssh_user=?,
			port_start=?, port_end=?, via_node_id=?, skip_udp_probe=?
		WHERE token=? AND used_at IS NULL AND expires_at > ?`,
		u.Name, u.Host, u.SSHPort, u.SSHUser, u.PortStart, u.PortEnd,
		nullInt64(u.ViaNodeID), u.SkipUDPProbe, token, time.Now().UTC())
	if err != nil {
		return fmt.Errorf("update pending enroll token: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("rows affected: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// EnrollTokenByValue looks up an enrollment, including its completion status.
func (s *Store) EnrollTokenByValue(ctx context.Context, token string) (*EnrollToken, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT token, name, host, ssh_port, ssh_user, port_start, port_end,
			via_node_id, skip_udp_probe, private_key, authorized_key, expires_at,
			used_at, node_id, created_at, target_node_id
		FROM enroll_tokens WHERE token = ?`, token)

	var t EnrollToken
	var via, nodeID, target sql.NullInt64
	var used sql.NullTime
	err := row.Scan(&t.Token, &t.Name, &t.Host, &t.SSHPort, &t.SSHUser,
		&t.PortStart, &t.PortEnd, &via, &t.SkipUDPProbe, &t.PrivateKey,
		&t.AuthorizedKey, &t.ExpiresAt, &used, &nodeID, &t.CreatedAt, &target)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("scan enroll token: %w", err)
	}
	if via.Valid {
		t.ViaNodeID = &via.Int64
	}
	if nodeID.Valid {
		t.NodeID = &nodeID.Int64
	}
	if target.Valid {
		t.TargetNodeID = &target.Int64
	}
	if used.Valid {
		t.UsedAt = &used.Time
	}
	return &t, nil
}

// MarkEnrollTokenUsed retires a token once it has produced a node.
func (s *Store) MarkEnrollTokenUsed(ctx context.Context, token string, nodeID int64) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE enroll_tokens SET used_at = ?, node_id = ?, private_key = X'', authorized_key = ''
		 WHERE token = ? AND used_at IS NULL`,
		time.Now().UTC(), nodeID, token)
	if err != nil {
		return fmt.Errorf("mark enroll token used: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("rows affected: %w", err)
	}
	// Zero rows means another request consumed the token first; treating that
	// as success would let one token enroll two nodes.
	if n == 0 {
		return fmt.Errorf("enroll token already used: %w", ErrConflict)
	}
	return nil
}

// ListPendingEnrollTokens returns tokens that have not been used or expired.
func (s *Store) ListPendingEnrollTokens(ctx context.Context) ([]*EnrollToken, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT token, name, host, ssh_port, ssh_user, port_start, port_end,
			via_node_id, skip_udp_probe, private_key, authorized_key, expires_at,
			used_at, node_id, created_at, target_node_id
		FROM enroll_tokens
		WHERE used_at IS NULL AND expires_at > ?
		ORDER BY created_at DESC`, time.Now().UTC())
	if err != nil {
		return nil, fmt.Errorf("query enroll tokens: %w", err)
	}
	defer rows.Close()

	var out []*EnrollToken
	for rows.Next() {
		var t EnrollToken
		var via, nodeID, target sql.NullInt64
		var used sql.NullTime
		if err := rows.Scan(&t.Token, &t.Name, &t.Host, &t.SSHPort, &t.SSHUser,
			&t.PortStart, &t.PortEnd, &via, &t.SkipUDPProbe, &t.PrivateKey,
			&t.AuthorizedKey, &t.ExpiresAt, &used, &nodeID, &t.CreatedAt,
			&target); err != nil {
			return nil, fmt.Errorf("scan enroll token: %w", err)
		}
		if via.Valid {
			t.ViaNodeID = &via.Int64
		}
		if target.Valid {
			t.TargetNodeID = &target.Int64
		}
		out = append(out, &t)
	}
	return out, rows.Err()
}

// Keep spent tickets queryable until expiry even across a reconciliation.
// Their keys were cleared when the node took ownership.
func (s *Store) PurgeExpiredEnrollTokens(ctx context.Context) error {
	now := time.Now().UTC()
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM enroll_tokens WHERE (used_at IS NOT NULL AND expires_at <= ?) OR expires_at < ?`,
		now, now.Add(-24*time.Hour))
	if err != nil {
		return fmt.Errorf("purge enroll tokens: %w", err)
	}
	return nil
}
