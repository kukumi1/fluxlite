package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
)

func (s *Server) registerBridgeAlerts(r chi.Router) {
	r.Get("/alerts", s.handleBridgeAlerts)
	r.Put("/alerts", s.handleSaveAlertSettings)
	r.Post("/alerts/test", s.handleTestAlert)
	r.Post("/alerts/sync-telegram", s.handleBridgeSyncTelegram)
	r.Get("/audit", s.handleAudit)
}

func bridgeTelegramSummary(cfg telegramConfig) map[string]any {
	return map[string]any{
		"telegram_enabled": cfg.Enabled,
		"telegram_bound":   cfg.canNotify(),
		"token_configured": cfg.Token != "",
		"bot_username":     cfg.BotUsername,
		"bound_username":   cfg.BoundUsername,
		"bound_user_id":    cfg.BoundUserID,
	}
}

func (s *Server) handleBridgeAlerts(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	settings, err := s.svc.AlertSettings(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取通知设置失败")
		return
	}
	t := s.telegram
	t.mu.Lock()
	err = t.load(ctx)
	cfg := t.cfg
	t.mu.Unlock()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取 Telegram 配置失败")
		return
	}
	out := bridgeTelegramSummary(cfg)
	out["settings"] = settings
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleBridgeSyncTelegram(w http.ResponseWriter, r *http.Request) {
	var req struct {
		BotToken string          `json:"bot_token"`
		ChatID   json.RawMessage `json:"chat_id"`
	}
	if decodeJSON(r, &req) != nil {
		writeError(w, http.StatusBadRequest, "请求格式错误")
		return
	}
	// Accept integer literals and signed decimal strings without a float64 conversion.
	raw := string(req.ChatID)
	if strings.HasPrefix(raw, `"`) {
		if json.Unmarshal(req.ChatID, &raw) != nil {
			writeError(w, http.StatusBadRequest, "Chat ID 格式错误")
			return
		}
	}
	chatID, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || chatID == 0 || strings.HasPrefix(raw, "+") {
		writeError(w, http.StatusBadRequest, "Chat ID 必须为非零整数")
		return
	}

	ctx := r.Context()
	token := strings.TrimSpace(req.BotToken)
	username, err := verifyTelegramBot(ctx, token)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	user, err := s.svc.Store().FirstUser(ctx)
	if err != nil {
		writeError(w, statusForError(err), "读取管理员账号失败")
		return
	}
	cfg := telegramConfig{
		Enabled: true, Token: token, BotUsername: username, PanelURL: s.externalBaseURL(r),
		UserID: user.ID, BoundUserID: chatID,
	}
	summary, err := s.telegram.syncBridgeConfig(ctx, cfg)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "保存 Telegram 配置失败")
		return
	}
	s.audit(r, "telegram.bridge_sync", "telegram", "")
	writeJSON(w, http.StatusOK, summary)
}

func (t *telegramState) syncBridgeConfig(ctx context.Context, cfg telegramConfig) (map[string]any, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.load(ctx); err != nil {
		return nil, err
	}
	old := t.cfg
	// Changing chats must not replay updates the same bot already handled.
	if old.Token == cfg.Token {
		cfg.Offset = old.Offset
		if old.UserID == cfg.UserID && old.BoundUserID == cfg.BoundUserID {
			cfg.BoundUsername = old.BoundUsername
		}
	}
	if old == cfg {
		return bridgeTelegramSummary(cfg), nil
	}
	t.cfg = cfg
	if err := t.save(ctx); err != nil {
		t.cfg = old
		return nil, err
	}
	t.revoke()
	t.status = "配置已保存"
	return bridgeTelegramSummary(cfg), nil
}
