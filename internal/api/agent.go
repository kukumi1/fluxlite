package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/kukumi1/fluxlite/internal/agentbin"
	"github.com/kukumi1/fluxlite/internal/agenthub"
)

// handleAgentSocket is an agent's connection. It is outside the session
// middleware and the login rate limit: the bearer token is a 256-bit secret,
// and agents reconnect after every panel restart by design.
func (s *Server) handleAgentSocket(w http.ResponseWriter, r *http.Request) {
	s.svc.ServeAgent(w, r)
}

// handleAgentBinary serves the panel's agent build to an installed agent
// that was told to upgrade.
func (s *Server) handleAgentBinary(w http.ResponseWriter, r *http.Request) {
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	bin, err := s.svc.AgentBinaryForToken(r.Context(), strings.TrimSpace(token), r.URL.Query().Get("arch"))
	switch {
	case errors.Is(err, agenthub.ErrUnknownAgent):
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	case errors.Is(err, agentbin.ErrNotBundled):
		writeError(w, http.StatusNotFound, err.Error())
		return
	case err != nil:
		writeError(w, statusForError(err), err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.Itoa(len(bin)))
	w.Header().Set("Cache-Control", "no-store")
	if _, err := w.Write(bin); err != nil {
		s.log.Warn("write agent binary", "error", err)
	}
}

func (s *Server) handleInstallAgent(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	result, err := s.svc.InstallAgent(r.Context(), s.externalBaseURL(r), id)
	if err != nil {
		writeError(w, statusForError(err), err.Error())
		return
	}
	s.audit(r, "node.install_agent", strconv.FormatInt(id, 10), result.PanelURL)
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) handleRemoveAgent(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := s.svc.RemoveAgent(r.Context(), id); err != nil {
		writeError(w, statusForError(err), err.Error())
		return
	}
	s.audit(r, "node.remove_agent", strconv.FormatInt(id, 10), "")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleListAgents(w http.ResponseWriter, r *http.Request) {
	agents, err := s.svc.NodeAgents(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, agents)
}
