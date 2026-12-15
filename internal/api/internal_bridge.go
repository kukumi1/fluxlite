package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/kukumi1/fluxlite/internal/auth"
	"github.com/kukumi1/fluxlite/internal/cryptox"
	"github.com/kukumi1/fluxlite/internal/service"
	"github.com/kukumi1/fluxlite/internal/store"
)

const bridgeActorKey contextKey = "bridge"

func (s *Server) registerBridge(r chi.Router) {
	r.Use(s.recoveryNoStore, s.requireLoopbackBridge)
	r.Post("/sso/issue", s.handleBridgeIssue)
	r.Post("/sso/revoke", s.handleBridgeRevoke)
	r.Get("/nodes", s.handleBridgeNodes)
	r.Post("/enroll/ticket", s.handleBridgeEnroll)
	r.Post("/nodes/{id}/reenroll", s.handleReenrollTicket)
	r.Post("/nodes/{id}/install-agent", s.handleInstallAgent)
	r.Post("/nodes/{id}/rename", s.handleBridgeRename)
	r.Put("/nodes/order", s.handleBridgeOrder)
	r.Delete("/nodes/{id}", s.handleBridgeDelete)
}

func (s *Server) requireLoopbackBridge(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isRawLoopback(r) {
			writeError(w, http.StatusForbidden, "bridge requires a loopback connection")
			return
		}
		ts := r.Header.Get("X-Pulse-Bridge-Ts")
		seconds, err := strconv.ParseInt(ts, 10, 64)
		now := time.Now().Unix()
		if err != nil || seconds < now-30 || seconds > now+30 {
			writeError(w, http.StatusUnauthorized, "invalid bridge timestamp")
			return
		}

		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				writeError(w, http.StatusRequestEntityTooLarge, "bridge body exceeds 1 MiB")
			} else {
				writeError(w, http.StatusBadRequest, "cannot read bridge body")
			}
			return
		}
		// Bind the exact query (including deletion flags) and original bytes,
		// before any handler decodes JSON or normalises the input.
		hash := sha256.Sum256(body)
		canonical := ts + "\n" + r.Method + "\n" + r.URL.RequestURI() + "\n" + hex.EncodeToString(hash[:])
		mac := hmac.New(sha256.New, []byte(s.bridgeSecret))
		mac.Write([]byte(canonical))
		expected := hex.EncodeToString(mac.Sum(nil))
		if !hmac.Equal([]byte(expected), []byte(r.Header.Get("X-Pulse-Bridge-Sig"))) {
			writeError(w, http.StatusUnauthorized, "invalid bridge signature")
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		ctx := context.WithValue(r.Context(), bridgeActorKey, true)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Server) handleBridgeIssue(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	st := s.svc.Store()
	user, err := st.FirstUser(ctx)
	if err != nil {
		writeError(w, statusForError(err), err.Error())
		return
	}
	token, err := cryptox.RandomToken(32)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "cannot generate session token")
		return
	}
	// A bridge login grants a panel session only. The console still requires
	// the operator's own password and, when enrolled, TOTP.
	expires := time.Now().UTC().Add(auth.SessionTTL)
	if err := st.CreateSession(ctx, token, user.ID, expires); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.audit(r, "auth.sso_issue", user.Username, "")
	writeJSON(w, http.StatusOK, map[string]any{
		"token": token, "username": user.Username, "expires_at": expires.Unix(),
		"max_age": int(auth.SessionTTL.Seconds()), "totp_enrolled": user.TOTPEnrolled,
	})
}

func (s *Server) handleBridgeRevoke(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token string `json:"token"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Token != "" {
		if err := s.auth.Logout(r.Context(), req.Token); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleBridgeNodes(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	st := s.svc.Store()
	nodes, err := st.ListNodes(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	routes, err := st.ListRoutes(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	users, err := st.ListSingBoxUsers(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	agents, err := s.svc.NodeAgents(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}

	routeCount := make(map[int64]int)
	for _, route := range routes {
		seen := make(map[int64]bool)
		for _, hop := range route.Hops {
			if !seen[hop.NodeID] {
				routeCount[hop.NodeID]++
				seen[hop.NodeID] = true
			}
		}
	}
	singBoxCount := make(map[int64]int)
	for _, u := range users {
		singBoxCount[u.NodeID]++
	}

	// Keep the projection explicit: a future field on model.Node must not
	// silently become part of the bridge response.
	out := make([]map[string]any, 0, len(nodes))
	for _, n := range nodes {
		agent := agents[n.ID]
		version := ""
		if agent != nil {
			version = agent.Version
		}
		out = append(out, map[string]any{
			"id": n.ID, "name": n.Name, "host": n.Host,
			"ipv6_address": n.IPv6Address, "ipv6_entry": n.IPv6Entry,
			"ssh_port": n.SSHPort, "ssh_user": n.SSHUser, "via_node_id": n.ViaNodeID,
			"port_start": n.PortStart, "port_end": n.PortEnd, "status": n.Status,
			"os_id": n.OSID, "arch": n.Arch, "init_system": n.InitSystem,
			"realm_version": n.RealmVersion, "udp_capable": n.UDPCapable,
			"ipv6_capable": n.IPv6Capable, "last_seen": n.LastSeen,
			"route_count": routeCount[n.ID], "singbox_count": singBoxCount[n.ID],
			"agent_installed": agent != nil, "agent_online": agent != nil && agent.Online,
			"agent_version": version,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"public_url": s.externalBaseURL(r), "nodes": out})
}

type autoAgentEntry struct {
	baseURL   string
	expiresAt time.Time
}

// Installation is best-effort. A restart forgets the request but leaves
// the durable enrollment ticket valid for its full lifetime.
func (s *Server) rememberAutoAgentTicket(ticket *service.EnrollTicket, base string) {
	s.autoAgentMu.Lock()
	defer s.autoAgentMu.Unlock()
	if s.autoAgentTickets == nil {
		s.autoAgentTickets = make(map[string]autoAgentEntry)
	}
	now := time.Now()
	for token, entry := range s.autoAgentTickets {
		if !entry.expiresAt.After(now) {
			delete(s.autoAgentTickets, token)
		}
	}
	s.autoAgentTickets[ticket.Token] = autoAgentEntry{baseURL: base, expiresAt: ticket.ExpiresAt}
}

func (s *Server) takeAutoAgentTicket(token string) (autoAgentEntry, bool) {
	s.autoAgentMu.Lock()
	defer s.autoAgentMu.Unlock()
	entry, ok := s.autoAgentTickets[token]
	delete(s.autoAgentTickets, token)
	return entry, ok && entry.expiresAt.After(time.Now())
}

func (s *Server) handleBridgeEnroll(w http.ResponseWriter, r *http.Request) {
	var req struct {
		service.EnrollRequest
		InstallAgent bool   `json:"install_agent"`
		BaseURL      string `json:"base_url"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	base := strings.TrimRight(trimmed(req.BaseURL), "/")
	if base == "" {
		base = s.externalBaseURL(r)
	}
	ticket, err := s.svc.CreateEnrollTicket(r.Context(), base, req.EnrollRequest)
	if err != nil {
		writeError(w, statusForError(err), err.Error())
		return
	}
	if req.InstallAgent {
		s.rememberAutoAgentTicket(ticket, base)
	}
	s.audit(r, "enroll.ticket", req.Name, req.Host)
	writeJSON(w, http.StatusCreated, ticket)
}

func (s *Server) handleBridgeRename(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	name := trimmed(req.Name)
	if err := s.svc.Store().RenameNode(r.Context(), id, name); err != nil {
		writeError(w, statusForError(err), err.Error())
		return
	}
	s.audit(r, "node.rename", strconv.FormatInt(id, 10), name)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id, "name": name})
}

func (s *Server) handleBridgeOrder(w http.ResponseWriter, r *http.Request) {
	s.handleReorder(w, r, "nodes.reorder", func(ctx context.Context, ids []int64) error {
		st := s.svc.Store()
		nodes, err := st.ListNodes(ctx)
		if err != nil {
			return err
		}
		remaining := make(map[int64]bool, len(nodes))
		for _, n := range nodes {
			remaining[n.ID] = true
		}
		merged := make([]int64, 0, len(nodes))
		for _, id := range ids {
			if remaining[id] {
				merged = append(merged, id)
				delete(remaining, id)
			}
		}
		for _, n := range nodes {
			if remaining[n.ID] {
				merged = append(merged, n.ID)
			}
		}
		return st.ReorderNodes(ctx, merged)
	})
}

func (s *Server) handleBridgeDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		writeErrorCode(w, http.StatusBadRequest, "invalid_id", "invalid node id")
		return
	}
	query := r.URL.Query()
	force := query.Get("force") == "1"
	err = s.svc.DeleteNode(r.Context(), id, force)
	if !force && errors.Is(err, service.ErrNodeUnreachable) && query.Get("auto_force_unreachable") == "1" {
		force = true
		err = s.svc.DeleteNode(r.Context(), id, true)
	}
	if err != nil {
		switch {
		case errors.Is(err, service.ErrNodeUnreachable):
			writeErrorCode(w, http.StatusConflict, "node_unreachable", err.Error())
		case errors.Is(err, service.ErrNodeInUse), errors.Is(err, store.ErrConflict):
			writeErrorCode(w, http.StatusConflict, "node_in_use", err.Error())
		case errors.Is(err, service.ErrSubscriptionPolicy):
			writeErrorCode(w, http.StatusConflict, "subscription_policy", err.Error())
		case errors.Is(err, store.ErrNotFound):
			writeErrorCode(w, http.StatusNotFound, "node_not_found", err.Error())
		default:
			writeErrorCode(w, http.StatusInternalServerError, "delete_failed", err.Error())
		}
		return
	}
	detail := ""
	if force {
		detail = "panel record only"
	}
	s.audit(r, "node.delete", strconv.FormatInt(id, 10), detail)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true, "forced": force})
}
