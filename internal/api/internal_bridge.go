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
	"github.com/kukumi1/fluxlite/internal/model"
	"github.com/kukumi1/fluxlite/internal/service"
	"github.com/kukumi1/fluxlite/internal/store"
)

const bridgeActorKey contextKey = "bridge"

func (s *Server) registerBridge(r chi.Router) {
	r.Use(s.recoveryNoStore, s.requireLoopbackBridge)
	r.Post("/sso/issue", s.handleBridgeIssue)
	r.Post("/sso/revoke", s.handleBridgeRevoke)
	r.Get("/nodes", s.handleBridgeNodes)
	r.Post("/nodes", s.handleBridgeCreateNode)
	r.Put("/nodes/{id}", s.handleBridgeUpdateNode)
	r.Post("/nodes/{id}/probe", s.handleProbeNode)
	r.Post("/nodes/{id}/install-realm", s.handleInstallRealm)
	r.Post("/enroll/ticket", s.handleBridgeEnroll)
	r.Put("/enroll/ticket/{token}", s.handleBridgeUpdateTicket)
	r.Get("/enroll/ticket/{token}", s.handleBridgeTicket)
	s.registerBridgeAlerts(r)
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

	out := make([]map[string]any, 0, len(nodes))
	for _, n := range nodes {
		agent := agents[n.ID]
		version := ""
		if agent != nil {
			version = agent.Version
		}
		item := bridgeNode(n)
		item["route_count"], item["singbox_count"] = routeCount[n.ID], singBoxCount[n.ID]
		item["agent_installed"] = agent != nil
		item["agent_online"] = agent != nil && agent.Online
		item["agent_version"] = version
		out = append(out, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"public_url": s.externalBaseURL(r), "nodes": out})
}

// Only explicitly listed fields may cross the bridge, even as model.Node grows.
func bridgeNode(n *model.Node) map[string]any {
	return map[string]any{
		"id": n.ID, "name": n.Name, "host": n.Host,
		"auth_type": n.AuthType, "skip_udp_probe": n.SkipUDPProbe,
		"ipv6_address": n.IPv6Address, "ipv6_entry": n.IPv6Entry,
		"ssh_port": n.SSHPort, "ssh_user": n.SSHUser, "via_node_id": n.ViaNodeID,
		"port_start": n.PortStart, "port_end": n.PortEnd, "status": n.Status,
		"os_id": n.OSID, "arch": n.Arch, "init_system": n.InitSystem,
		"realm_version": n.RealmVersion, "udp_capable": n.UDPCapable,
		"ipv6_capable": n.IPv6Capable, "last_seen": n.LastSeen,
	}
}

func (s *Server) handleBridgeCreateNode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		service.NodeInput
		InstallAgent bool   `json:"install_agent"`
		PulseCommand string `json:"pulse_command"`
		BaseURL      string `json:"base_url"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.PortStart == 0 && req.PortEnd == 0 {
		req.PortStart, req.PortEnd = 10000, 65535
	}
	if req.SSHPort == 0 {
		req.SSHPort = 22
	}
	if req.SSHUser == "" {
		req.SSHUser = "root"
	}
	ctx := r.Context()
	node, err := s.svc.CreateNode(ctx, req.NodeInput)
	if err != nil {
		writeError(w, statusForError(err), err.Error())
		return
	}
	probeCtx, cancelProbe := context.WithTimeout(ctx, 45*time.Second)
	probe, err := s.svc.ProbeNode(probeCtx, node.ID)
	cancelProbe()
	if err != nil {
		message := "SSH probe failed: " + err.Error()
		if cleanupErr := s.svc.Store().DeleteNode(context.Background(), node.ID); cleanupErr != nil {
			message += "; failed to remove node " + strconv.FormatInt(node.ID, 10) + ": " + cleanupErr.Error()
		}
		writeError(w, http.StatusBadGateway, message)
		return
	}
	s.audit(r, "node.bridge_create", node.Name, node.Addr())

	// The probe persisted newly discovered capabilities. Return those values
	// even when either optional installer fails.
	node, err = s.svc.Store().NodeByID(ctx, node.ID)
	if err != nil {
		writeError(w, statusForError(err), err.Error())
		return
	}
	var agentConnected, pulseInstalled bool
	var agentWarning, pulseError string
	if req.InstallAgent {
		agentCtx, cancelAgent := context.WithTimeout(ctx, 90*time.Second)
		result, err := s.svc.InstallAgent(agentCtx, s.bridgeBaseURL(r, req.BaseURL), node.ID)
		cancelAgent()
		if err != nil {
			agentWarning = err.Error()
		} else {
			agentConnected = result.Connected
		}
	}
	if strings.TrimSpace(req.PulseCommand) != "" {
		cmdCtx, cancelCommand := context.WithTimeout(ctx, 90*time.Second)
		_, err := s.svc.RunNodeCommand(cmdCtx, node.ID, req.PulseCommand)
		cancelCommand()
		pulseInstalled = err == nil
		if err != nil {
			pulseError = err.Error()
		}
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"node": bridgeNode(node), "probe": probe,
		"agent_connected": agentConnected, "agent_warning": agentWarning,
		"pulse_installed": pulseInstalled, "pulse_error": pulseError,
	})
}

func (s *Server) handleBridgeUpdateNode(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	node, err := s.svc.Store().NodeByID(ctx, id)
	if err != nil {
		writeError(w, statusForError(err), err.Error())
		return
	}
	// Port-pool edits may omit connection settings. Explicit null still
	// clears the jump host and explicit false still enables UDP probing.
	in := service.NodeInput{
		Host: node.Host, SSHPort: node.SSHPort, SSHUser: node.SSHUser,
		ViaNodeID: node.ViaNodeID, SkipUDP: node.SkipUDPProbe, IPv6Entry: node.IPv6Entry,
		PortStart: node.PortStart, PortEnd: node.PortEnd,
	}
	if err := decodeJSON(r, &in); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	node, err = s.svc.UpdateNode(ctx, id, in)
	if err != nil {
		writeError(w, statusForError(err), err.Error())
		return
	}
	s.audit(r, "node.bridge_update", node.Name, node.Addr())
	writeJSON(w, http.StatusOK, map[string]any{"node": bridgeNode(node)})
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
	s.rememberAutoAgentTicketLocked(ticket.Token, ticket.ExpiresAt, base)
}

func (s *Server) rememberAutoAgentTicketLocked(token string, expires time.Time, base string) {
	if s.autoAgentTickets == nil {
		s.autoAgentTickets = make(map[string]autoAgentEntry)
	}
	now := time.Now()
	for token, entry := range s.autoAgentTickets {
		if !entry.expiresAt.After(now) {
			delete(s.autoAgentTickets, token)
		}
	}
	s.autoAgentTickets[token] = autoAgentEntry{baseURL: base, expiresAt: expires}
}

func (s *Server) takeAutoAgentTicket(token string) (autoAgentEntry, bool) {
	s.autoAgentMu.Lock()
	defer s.autoAgentMu.Unlock()
	entry, ok := s.autoAgentTickets[token]
	delete(s.autoAgentTickets, token)
	return entry, ok && entry.expiresAt.After(time.Now())
}

func (s *Server) bridgeBaseURL(r *http.Request, raw string) string {
	if base := strings.TrimRight(trimmed(raw), "/"); base != "" {
		return base
	}
	return s.externalBaseURL(r)
}

func (s *Server) handleBridgeEnroll(w http.ResponseWriter, r *http.Request) {
	var req struct {
		service.EnrollRequest
		AutoDetect   bool   `json:"auto_detect"`
		InstallAgent bool   `json:"install_agent"`
		BaseURL      string `json:"base_url"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	base := s.bridgeBaseURL(r, req.BaseURL)
	create := s.svc.CreateEnrollTicket
	if req.AutoDetect {
		create = s.svc.CreateAutoEnrollTicket
	}
	ticket, err := create(r.Context(), base, req.EnrollRequest)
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

func (s *Server) handleBridgeTicket(w http.ResponseWriter, r *http.Request) {
	t, err := s.svc.Store().EnrollTokenByValue(r.Context(), chi.URLParam(r, "token"))
	if err != nil {
		writeError(w, statusForError(err), err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"token": t.Token, "used": t.UsedAt != nil, "node_id": t.NodeID,
		"expired": t.UsedAt == nil && !t.Usable(time.Now().UTC()),
	})
}

func (s *Server) handleBridgeUpdateTicket(w http.ResponseWriter, r *http.Request) {
	var req struct {
		service.EnrollRequest
		InstallAgent *bool  `json:"install_agent"`
		BaseURL      string `json:"base_url"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	token := chi.URLParam(r, "token")
	if err := s.updateBridgeTicket(r.Context(), token, req.EnrollRequest, req.InstallAgent, s.bridgeBaseURL(r, req.BaseURL)); err != nil {
		writeError(w, statusForError(err), err.Error())
		return
	}
	s.audit(r, "enroll.ticket_update", req.Name, req.Host)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) updateBridgeTicket(ctx context.Context, token string, req service.EnrollRequest, install *bool, base string) error {
	if install == nil {
		return s.svc.UpdateAutoEnrollTicket(ctx, token, req)
	}
	// A reporting node must not consume the old installation preference
	// between the database update and its matching in-memory change.
	s.autoAgentMu.Lock()
	defer s.autoAgentMu.Unlock()
	t, err := s.svc.Store().EnrollTokenByValue(ctx, token)
	if err != nil {
		return err
	}
	if err := s.svc.UpdateAutoEnrollTicket(ctx, token, req); err != nil {
		return err
	}
	if *install {
		s.rememberAutoAgentTicketLocked(token, t.ExpiresAt, base)
	} else {
		delete(s.autoAgentTickets, token)
	}
	return nil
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
