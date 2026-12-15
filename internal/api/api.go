// Package api exposes the HTTP interface: a JSON API under /api and the
// embedded single-page frontend everywhere else.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/kukumi1/fluxlite/internal/auth"
	"github.com/kukumi1/fluxlite/internal/model"
	"github.com/kukumi1/fluxlite/internal/service"
	"github.com/kukumi1/fluxlite/internal/store"
)

const sessionCookie = "fluxlite_session"

// auditWriteTimeout bounds an audit write that has outlived its request.
const auditWriteTimeout = 5 * time.Second

type contextKey string

const userContextKey contextKey = "user"
const rawRemoteAddrKey contextKey = "rawRemoteAddr"

// Server wires the API handlers together.
type Server struct {
	auth         *auth.Service
	svc          *service.Service
	log          *slog.Logger
	static       http.Handler
	secure       bool
	limiter      *rateLimiter
	telegram     *telegramState
	bridgeSecret string
	publicURL    string

	autoAgentMu      sync.Mutex
	autoAgentTickets map[string]autoAgentEntry
}

// Config configures the HTTP server.
type Config struct {
	Auth    *auth.Service
	Service *service.Service
	Logger  *slog.Logger
	Static  http.Handler
	// SecureCookies marks session cookies Secure. It is on whenever the panel
	// is reached over HTTPS, which is the supported deployment.
	SecureCookies bool
	// BridgeSecret enables signed requests from the local management panel.
	BridgeSecret string
	// PublicURL overrides the request origin for links used outside the panel.
	PublicURL string
}

func NewServer(cfg Config) *Server {
	return &Server{
		auth:         cfg.Auth,
		svc:          cfg.Service,
		log:          cfg.Logger,
		static:       cfg.Static,
		secure:       cfg.SecureCookies,
		limiter:      newRateLimiter(10, time.Minute),
		telegram:     newTelegramState(cfg.Service),
		bridgeSecret: cfg.BridgeSecret,
		publicURL:    cfg.PublicURL,
	}
}

// Handler builds the HTTP routes.
func (s *Server) Handler() http.Handler {
	return s.panelHandler()
}

func (s *Server) panelHandler() http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(saveRawRemoteAddr)
	r.Use(middleware.RealIP)
	r.Use(middleware.Recoverer)
	r.Use(securityHeaders)

	r.Route("/api", func(r chi.Router) {
		// chi answers these with an empty body by default, which leaves an API
		// client staring at a bare status code.
		r.NotFound(func(w http.ResponseWriter, r *http.Request) {
			writeError(w, http.StatusNotFound, "no such endpoint: "+r.Method+" "+r.URL.Path)
		})
		r.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
			writeError(w, http.StatusMethodNotAllowed, r.Method+" is not allowed on "+r.URL.Path)
		})

		if s.bridgeSecret != "" {
			r.Route("/internal", s.registerBridge)
		}

		r.With(s.recoveryNoStore, s.rateLimit).Post("/telegram/auth", s.handleTelegramAuth)
		r.With(s.recoveryNoStore, s.requireAuth).Get("/telegram/machine-draft", s.handleTelegramMachineDraft)
		r.With(s.recoveryNoStore, s.requireAuth).Get("/account/telegram", s.handleTelegramStatus)
		r.With(s.recoveryNoStore, s.requireAuth, s.rateLimit).Put("/account/telegram", s.handleTelegramConfig)
		r.With(s.recoveryNoStore, s.requireAuth, s.rateLimit).Post("/account/telegram/bind", s.handleTelegramBind)
		r.With(s.recoveryNoStore, s.requireAuth, s.rateLimit).Delete("/account/telegram/bind", s.handleTelegramBind)
		r.Get("/setup/status", s.handleSetupStatus)
		r.With(s.rateLimit).Post("/setup", s.handleSetup)
		r.With(s.rateLimit).Post("/setup/confirm", s.handleSetupConfirm)
		r.With(s.rateLimit).Post("/login", s.handleLogin)
		r.With(s.recoveryNoStore, s.rateLimit).Post("/recovery/question", s.handleRecoveryQuestion)
		r.With(s.recoveryNoStore, s.rateLimit).Post("/recovery/reset", s.handleRecoveryReset)
		r.With(s.recoveryNoStore, s.requireAuth).Get("/subscriptions/{id}/link", s.handleSubscriptionLink)
		r.With(s.recoveryNoStore, s.requireAuth).Get("/account/recovery", s.handleRecoveryStatus)
		r.With(s.recoveryNoStore, s.requireAuth, s.rateLimit).Post("/account/recovery", s.handleConfigureRecovery)
		r.With(s.recoveryNoStore, s.requireAuth, s.rateLimit).Delete("/account/recovery", s.handleDisableRecovery)

		// The installer authenticates with its one-shot enrollment token
		// rather than a session, since it runs on a bare machine.
		r.With(s.rateLimit).Get("/enroll/key", s.handleEnrollKey)
		r.With(s.rateLimit).Get("/enroll/realm", s.handleEnrollRealm)
		r.With(s.rateLimit).Post("/enroll/report", s.handleEnrollReport)
		r.Get("/agent/ws", s.handleAgentSocket)
		r.Get("/agent/binary", s.handleAgentBinary)

		r.Group(func(r chi.Router) {
			r.Use(s.requireAuth)

			s.registerSubscriptions(r)
			r.Post("/logout", s.handleLogout)
			r.Get("/me", s.handleMe)
			r.Post("/password", s.handleChangePassword)
			r.Post("/account/username", s.handleChangeUsername)
			r.Post("/account/totp/begin", s.handleBeginTOTP)
			r.Post("/account/totp/enable", s.handleEnableTOTP)
			r.Post("/account/totp/disable", s.handleDisableTOTP)
			r.Post("/account/sessions/revoke", s.handleRevokeSessions)
			r.Post("/account/avatar", s.handleSetAvatar)
			r.Delete("/account/avatar", s.handleClearAvatar)

			r.Post("/enroll/ticket", s.handleEnrollTicket)

			r.Get("/nodes", s.handleListNodes)
			r.Post("/nodes", s.handleCreateNode)
			r.Put("/nodes/order", s.handleReorderNodes)
			r.Get("/nodes/{id}", s.handleGetNode)
			r.Put("/nodes/{id}", s.handleUpdateNode)
			r.Delete("/nodes/{id}", s.handleDeleteNode)
			r.Post("/nodes/{id}/probe", s.handleProbeNode)
			r.Post("/nodes/{id}/realm", s.handleInstallRealm)
			r.Post("/nodes/{id}/agent", s.handleInstallAgent)
			r.Delete("/nodes/{id}/agent", s.handleRemoveAgent)
			r.Get("/agents", s.handleListAgents)
			r.Get("/nodes/{id}/singbox/scan", s.handleScanSingBox)
			r.Post("/nodes/{id}/reenroll", s.handleReenrollTicket)

			r.Get("/routes", s.handleListRoutes)
			r.Post("/routes", s.handleCreateRoute)
			r.Put("/routes/order", s.handleReorderRoutes)
			r.Get("/routes/{id}", s.handleGetRoute)
			r.Put("/routes/{id}", s.handleUpdateRoute)
			r.Delete("/routes/{id}", s.handleDeleteRoute)
			r.Post("/routes/{id}/apply", s.handleApplyRoute)
			r.Post("/routes/{id}/verify", s.handleVerifyRoute)
			r.Post("/routes/{id}/stop", s.handleStopRoute)
			r.Post("/routes/{id}/start", s.handleStartRoute)

			r.Get("/routes/{id}/traffic", s.handleRouteTraffic)

			r.Get("/status", s.handleStatus)
			r.Get("/traffic", s.handleTraffic)
			r.Get("/traffic/daily", s.handleDailyTotals)
			r.Get("/quotas", s.handleQuotas)
			r.Get("/metrics", s.handleMetrics)
			r.Get("/events", s.handleEvents)
			r.Get("/online-ips", s.handleOnlineIPs)
			r.Get("/singbox/users", s.handleListSingBoxUsers)
			r.Post("/singbox/users", s.handleCreateSingBoxUser)
			r.Put("/singbox/users/{id}", s.handleUpdateSingBoxUser)
			r.Put("/singbox/users/{id}/port", s.handleChangeSingBoxPort)
			r.Post("/singbox/users/{id}/start", s.handleStartSingBoxUser)
			r.Post("/singbox/users/{id}/stop", s.handleStopSingBoxUser)
			r.Post("/singbox/users/{id}/top-up", s.handleTopUpSingBoxUser)
			r.Post("/singbox/users/{id}/reduce", s.handleReduceSingBoxQuota)
			r.Post("/singbox/users/{id}/reset", s.handleResetSingBoxUser)
			r.Post("/singbox/users/{id}/expiry", s.handleExtendSingBoxExpiry)
			r.Post("/singbox/users/{id}/adopt", s.handleAdoptSingBoxUser)
			r.Get("/singbox/users/{id}/export", s.handleExportSingBoxUser)
			r.Delete("/singbox/users/{id}", s.handleDeleteSingBoxUser)
			r.Get("/alerts/settings", s.handleAlertSettings)
			r.Put("/alerts/settings", s.handleSaveAlertSettings)
			r.Post("/alerts/test", s.handleTestAlert)
			r.Get("/audit", s.handleAudit)
			r.Get("/traffic-audit", s.handleTrafficAudit)

			// Unlocking is reachable from an ordinary session; everything it
			// unlocks is not.
			r.Get("/console/status", s.handleConsoleStatus)
			r.With(s.rateLimit).Post("/console/unlock", s.handleConsoleUnlock)

			r.Group(func(r chi.Router) {
				r.Use(s.requireConsoleUnlocked)

				r.Get("/nodes/{id}/console", s.handleConsole)
				r.Get("/console/commands", s.handleListConsoleCommands)
				r.Post("/console/commands", s.handleCreateConsoleCommand)
				r.Delete("/console/commands/{id}", s.handleDeleteConsoleCommand)
			})
		})
	})

	r.With(s.recoveryNoStore, s.rateLimit).Get("/sub/{token}", s.handleSubscriptionDownload)
	r.Get("/enroll.sh", s.handleEnrollScript)
	r.Get("/uninstall.sh", s.handleUninstallScript)

	if s.static != nil {
		// The Mini App also accepts /telegram/ where relative asset URLs
		// resolve one directory deeper than on /telegram.
		r.Handle("/telegram/assets/*", http.StripPrefix("/telegram", s.static))
		r.NotFound(s.static.ServeHTTP)
	}
	return r
}

// RealIP rewrites RemoteAddr for logging and rate limiting. Only the socket
// peer can establish that a request came through a local connection.
func saveRawRemoteAddr(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), rawRemoteAddrKey, r.RemoteAddr)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func isRawLoopback(r *http.Request) bool {
	addr, _ := r.Context().Value(rawRemoteAddrKey).(string)
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	return net.ParseIP(host).IsLoopback()
}

// securityHeaders sets defensive headers on every response. The CSP is strict
// because the panel renders no third-party content.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		frame, ancestors := "DENY", "'none'"
		if isRawLoopback(r) && r.Header.Get("X-Pulse-Embed") == "1" {
			frame, ancestors = "SAMEORIGIN", "'self'"
		}
		h.Set("X-Frame-Options", frame)
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy",
			"default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-ancestors "+ancestors)
		if r.URL.Path == "/telegram" || r.URL.Path == "/telegram/" {
			h.Del("X-Frame-Options")
			h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self' https://telegram.org; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-ancestors https://web.telegram.org https://*.telegram.org")
		}
		next.ServeHTTP(w, r)
	})
}

// requireAuth rejects requests without a valid session.
func (s *Server) requireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			s.authenticateTelegram(w, r, next)
			return
		}
		cookie, err := r.Cookie(sessionCookie)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "not authenticated")
			return
		}
		user, err := s.auth.Authenticate(r.Context(), cookie.Value)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "session expired")
			return
		}
		ctx := context.WithValue(r.Context(), userContextKey, user)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func userFrom(ctx context.Context) *store.User {
	u, _ := ctx.Value(userContextKey).(*store.User)
	return u
}

// rateLimit throttles unauthenticated endpoints per client address.
func (s *Server) rateLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.limiter.allow(clientIP(r)) {
			writeError(w, http.StatusTooManyRequests, "too many attempts, slow down")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// rateLimiter is a fixed-window counter keyed by client address.
type rateLimiter struct {
	limit  int
	window time.Duration

	mu      sync.Mutex
	entries map[string]*window
}

type window struct {
	count int
	start time.Time
}

func newRateLimiter(limit int, w time.Duration) *rateLimiter {
	return &rateLimiter{limit: limit, window: w, entries: make(map[string]*window)}
}

func (l *rateLimiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	e, ok := l.entries[key]
	if !ok || now.Sub(e.start) > l.window {
		l.entries[key] = &window{count: 1, start: now}
		l.sweep(now)
		return true
	}
	if e.count >= l.limit {
		return false
	}
	e.count++
	return true
}

// sweep drops expired entries so the map cannot grow without bound under a
// spray of distinct source addresses.
func (l *rateLimiter) sweep(now time.Time) {
	if len(l.entries) < 1024 {
		return
	}
	for k, e := range l.entries {
		if now.Sub(e.start) > l.window {
			delete(l.entries, k)
		}
	}
}

func (s *Server) setSessionCookie(w http.ResponseWriter, token string, expires time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		Expires:  expires,
		HttpOnly: true,
		Secure:   s.secure,
		SameSite: http.SameSiteStrictMode,
	})
}

func (s *Server) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   s.secure,
		SameSite: http.SameSiteStrictMode,
	})
}

// audit records an operator action, logging rather than failing the request
// when the write itself errors.
func (s *Server) audit(r *http.Request, action, target, detail string) {
	actor := "anonymous"
	if r.Context().Value(bridgeActorKey) == true {
		actor = "pulse"
	}
	if u := userFrom(r.Context()); u != nil {
		actor = u.Username
	}
	if actorID, ok := r.Context().Value(telegramActorKey).(int64); ok {
		actor = "telegram:" + strconv.FormatInt(actorID, 10) + ":" + actor
	}
	entry := &model.AuditLog{
		Actor:  actor,
		Action: action,
		Target: target,
		Detail: detail,
		IP:     clientIP(r),
	}

	// Audit is called after the action has taken effect, so tying the write to
	// the request context gets the ordering exactly backwards: the client
	// disconnecting erases the record of something that already happened, and
	// the slow requests most likely to be abandoned are the ones worth
	// recording. Detach, but keep a deadline so a stuck write cannot pile up.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), auditWriteTimeout)
	defer cancel()

	if err := s.svc.Store().AppendAudit(ctx, entry); err != nil {
		s.log.Error("append audit log", "action", action, "error", err)
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if payload == nil {
		return
	}
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		// The status line is already sent, so the only useful action left is
		// to stop writing.
		return
	}
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// writeErrorCode adds a code the page acts on, for an error it offers a way
// out of rather than only shows.
func writeErrorCode(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{"error": msg, "code": code})
}

// statusForError maps domain errors onto HTTP status codes so handlers do not
// each re-derive the mapping.
func statusForError(err error) int {
	switch {
	case errors.Is(err, store.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, store.ErrConflict):
		return http.StatusConflict
	case errors.Is(err, auth.ErrInvalidCredentials), errors.Is(err, auth.ErrNoSession):
		return http.StatusUnauthorized
	case errors.Is(err, auth.ErrAccountLocked):
		return http.StatusTooManyRequests
	case errors.Is(err, auth.ErrSetupClosed):
		return http.StatusForbidden
	default:
		return http.StatusBadRequest
	}
}

func decodeJSON(r *http.Request, dst any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return errors.New("invalid request body: " + err.Error())
	}
	return nil
}

func trimmed(s string) string { return strings.TrimSpace(s) }
