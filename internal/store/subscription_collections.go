package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type SubscriptionCandidate struct {
	UserID           int64  `json:"user_id"`
	NodeID           int64  `json:"node_id"`
	Name             string `json:"name"`
	NodeName         string `json:"node_name"`
	Protocol         string `json:"protocol"`
	Port             int    `json:"port"`
	SubscriptionID   *int64 `json:"subscription_id"`
	SubscriptionName string `json:"subscription_name"`
}

func (s *Store) SubscriptionCandidates(ctx context.Context) ([]SubscriptionCandidate, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT u.id,u.node_id,u.name,n.name,u.protocol,u.port,m.subscription_id,COALESCE(s.name,'') FROM singbox_users u JOIN nodes n ON n.id=u.node_id LEFT JOIN subscription_members m ON m.user_id=u.id LEFT JOIN subscriptions s ON s.id=m.subscription_id WHERE u.source='managed' ORDER BY u.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SubscriptionCandidate{}
	for rows.Next() {
		var v SubscriptionCandidate
		if err = rows.Scan(&v.UserID, &v.NodeID, &v.Name, &v.NodeName, &v.Protocol, &v.Port, &v.SubscriptionID, &v.SubscriptionName); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// A single write transaction reserves all selected nodes or none. The primary
// key on user_id is the final exclusivity guard across concurrent requests.
func (s *Store) CreateSubscriptionCollection(ctx context.Context, v *Subscription, ids []int64, hash, secret []byte) error {
	if len(ids) < 1 || len(ids) > 100 {
		return ErrConflict
	}
	v.CreatedAt = time.Now().UTC()
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		r, err := tx.ExecContext(ctx, `INSERT INTO subscriptions(name,enabled,status,quota_bytes,used_bytes,created_at,token_hash,token_secret,mode) VALUES(?,1,'active',0,0,?,?,?,'collection')`, v.Name, v.CreatedAt, hash, secret)
		if err != nil {
			return err
		}
		id, err := r.LastInsertId()
		if err != nil {
			return err
		}
		members := make([]SubscriptionMember, 0, len(ids))
		for _, uid := range ids {
			m, err := addCollectionMember(ctx, tx, id, uid)
			if err != nil {
				return err
			}
			members = append(members, m)
		}
		v.ID = id
		v.Members = members
		return nil
	})
	if err == nil {
		v.Mode = "collection"
		v.Enabled = true
		v.Status = "active"
		v.LinkAvailable = len(secret) > 0
	}
	return err
}

// addCollectionMember puts one panel-made node into a collection; a node
// that is missing, external, or already in a subscription is a conflict.
func addCollectionMember(ctx context.Context, tx *sql.Tx, subscriptionID, uid int64) (SubscriptionMember, error) {
	var m SubscriptionMember
	var source string
	err := tx.QueryRowContext(ctx, `SELECT id,node_id,protocol,source FROM singbox_users WHERE id=?`, uid).Scan(&m.UserID, &m.NodeID, &m.Protocol, &source)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && source != "managed") {
		return m, ErrConflict
	}
	if err != nil {
		return m, err
	}
	var occupied int
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM subscription_members WHERE user_id=?`, uid).Scan(&occupied); err != nil {
		return m, err
	}
	if occupied != 0 {
		return m, ErrConflict
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO subscription_members(subscription_id,user_id,node_id,protocol) VALUES(?,?,?,?)`, subscriptionID, uid, m.NodeID, m.Protocol)
	return m, err
}

// SetSubscriptionCollectionMembers makes a collection hold exactly ids: the
// ones left out are released, the new ones taken as when it was created. The
// link stays the same.
func (s *Store) SetSubscriptionCollectionMembers(ctx context.Context, id int64, ids []int64) error {
	if len(ids) < 1 || len(ids) > 100 {
		return ErrConflict
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		var mode string
		err := tx.QueryRowContext(ctx, `SELECT mode FROM subscriptions WHERE id=?`, id).Scan(&mode)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if mode != "collection" {
			return ErrConflict
		}
		rows, err := tx.QueryContext(ctx, `SELECT user_id FROM subscription_members WHERE subscription_id=?`, id)
		if err != nil {
			return err
		}
		current := map[int64]bool{}
		for rows.Next() {
			var uid int64
			if err = rows.Scan(&uid); err != nil {
				rows.Close()
				return err
			}
			current[uid] = true
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return err
		}
		keep := make(map[int64]bool, len(ids))
		for _, uid := range ids {
			keep[uid] = true
			if current[uid] {
				continue
			}
			if _, err = addCollectionMember(ctx, tx, id, uid); err != nil {
				return err
			}
		}
		for uid := range current {
			if keep[uid] {
				continue
			}
			if _, err = tx.ExecContext(ctx, `DELETE FROM subscription_members WHERE subscription_id=? AND user_id=?`, id, uid); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) DeleteSubscriptionCollection(ctx context.Context, id int64) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		var mode string
		if err := tx.QueryRowContext(ctx, `SELECT mode FROM subscriptions WHERE id=?`, id).Scan(&mode); err != nil {
			return err
		}
		if mode != "collection" {
			return ErrConflict
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM subscription_members WHERE subscription_id=?`, id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM subscriptions WHERE id=?`, id)
		return err
	})
}
