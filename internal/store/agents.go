package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/kukumi1/fluxlite/internal/model"
)

// PutNodeAgent records an agent installed on a node, replacing any earlier
// one: a reinstall issues a new token and the old one must stop working.
func (s *Store) PutNodeAgent(ctx context.Context, nodeID int64, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO node_agents (node_id, token_hash, installed_at, last_report_at)
		VALUES (?, ?, ?, NULL)
		ON CONFLICT(node_id) DO UPDATE SET
			token_hash = excluded.token_hash,
			installed_at = excluded.installed_at,
			last_report_at = NULL`,
		nodeID, tokenHash, time.Now().UTC())
	if err != nil {
		return fmt.Errorf("record node agent: %w", err)
	}
	return nil
}

// DeleteNodeAgent forgets a node's agent; reports carrying its token are
// refused from then on.
func (s *Store) DeleteNodeAgent(ctx context.Context, nodeID int64) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM node_agents WHERE node_id = ?`, nodeID); err != nil {
		return fmt.Errorf("delete node agent: %w", err)
	}
	return nil
}

// NodeAgent returns the agent on one node, or ErrNotFound when it has none.
func (s *Store) NodeAgent(ctx context.Context, nodeID int64) (*model.NodeAgent, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT node_id, installed_at, last_report_at FROM node_agents WHERE node_id = ?`, nodeID)
	a, err := scanNodeAgent(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("query node agent: %w", err)
	}
	return a, nil
}

// NodeIDForAgentToken resolves a report's token to the node it belongs to.
func (s *Store) NodeIDForAgentToken(ctx context.Context, tokenHash string) (int64, error) {
	var id int64
	err := s.db.QueryRowContext(ctx,
		`SELECT node_id FROM node_agents WHERE token_hash = ?`, tokenHash).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, fmt.Errorf("resolve agent token: %w", err)
	}
	return id, nil
}

// RecordAgentReports stores agents' latest readings in one transaction. A
// reading whose node no longer has an agent is skipped and its node returned:
// the agent was removed while the reading waited to be written.
func (s *Store) RecordAgentReports(ctx context.Context, readings []*model.NodeMetrics) (gone []int64, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		gone = gone[:0]
		for _, m := range readings {
			res, err := tx.ExecContext(ctx,
				`UPDATE node_agents SET last_report_at = ? WHERE node_id = ?`, m.CollectedAt, m.NodeID)
			if err != nil {
				return fmt.Errorf("note agent report: %w", err)
			}
			if n, err := res.RowsAffected(); err != nil {
				return fmt.Errorf("note agent report: %w", err)
			} else if n == 0 {
				gone = append(gone, m.NodeID)
				continue
			}
			if err := upsertNodeMetrics(ctx, tx, m); err != nil {
				return err
			}
		}
		return nil
	})
	return gone, err
}

// ListNodeAgents returns every installed agent keyed by node id.
func (s *Store) ListNodeAgents(ctx context.Context) (map[int64]*model.NodeAgent, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT node_id, installed_at, last_report_at FROM node_agents`)
	if err != nil {
		return nil, fmt.Errorf("query node agents: %w", err)
	}
	defer rows.Close()

	out := make(map[int64]*model.NodeAgent)
	for rows.Next() {
		a, err := scanNodeAgent(rows)
		if err != nil {
			return nil, fmt.Errorf("scan node agent: %w", err)
		}
		out[a.NodeID] = a
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate node agents: %w", err)
	}
	return out, nil
}

func scanNodeAgent(row interface{ Scan(...any) error }) (*model.NodeAgent, error) {
	var a model.NodeAgent
	var last sql.NullTime
	if err := row.Scan(&a.NodeID, &a.InstalledAt, &last); err != nil {
		return nil, err
	}
	if last.Valid {
		a.LastReportAt = &last.Time
	}
	return &a, nil
}
