package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kukumi1/fluxlite/internal/model"
	"github.com/kukumi1/fluxlite/internal/service"
	"github.com/kukumi1/fluxlite/internal/store"
)

func TestBridgeAlertsAndAudit(t *testing.T) {
	srv, st := newBridgeServer(t)
	h := srv.Handler()
	body := bridgeCall(t, h, "GET", "/alerts", "", 200)
	if !strings.Contains(body, `"telegram_bound":false`) || !strings.Contains(body, `"token_configured":false`) {
		t.Fatal(body)
	}
	bridgeCall(t, h, "POST", "/alerts/test", "", 409)
	bridgeCall(t, h, "PUT", "/alerts", `{"daily_hour":24}`, 400)
	body = bridgeCall(t, h, "PUT", "/alerts", `{"daily_hour":17,"events":{"node_offline":true}}`, 200)
	var saved service.AlertSettings
	if err := json.Unmarshal([]byte(body), &saved); err != nil || saved.DailyHour != 17 || !saved.Events.NodeOffline {
		t.Fatalf("save: %s (%v)", body, err)
	}
	body = bridgeCall(t, h, "GET", "/alerts", "", 200)
	var got struct {
		Settings service.AlertSettings `json:"settings"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil || got.Settings.Events != saved.Events || got.Settings.DailyHour != saved.DailyHour {
		t.Fatalf("read: %s (%v)", body, err)
	}
	entries := func(path string) []model.AuditLog {
		t.Helper()
		body := bridgeCall(t, h, "GET", path, "", 200)
		var out []model.AuditLog
		if err := json.Unmarshal([]byte(body), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if logs := entries("/audit"); len(logs) != 1 || logs[0].Actor != "pulse" || logs[0].Action != "alerts.settings" {
		t.Fatalf("unexpected audit: %v", logs)
	}
	for range 200 {
		if err := st.AppendAudit(t.Context(), &model.AuditLog{Actor: "operator", Action: "test"}); err != nil {
			t.Fatal(err)
		}
	}
	for path, limit := range map[string]int{"/audit": 200, "/audit?limit=200": 200, "/audit?limit=1": 1} {
		if n := len(entries(path)); n != limit {
			t.Errorf("%s returned %d entries, want %d", path, n, limit)
		}
	}
}

func TestBridgeTelegramSync(t *testing.T) {
	srv, st := newBridgeServer(t)
	h := srv.Handler()
	if err := st.CreateUser(t.Context(), &store.User{Username: "operator"}); err != nil {
		t.Fatal(err)
	}
	const token = "123:bridge-test-token-never-expose"
	var sentTo []int64
	verified := 0
	mockTelegramPollHTTP(t, func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/bot" + token + "/getMe":
			verified++
			return telegramPollResponse(`{"ok":true,"result":{"is_bot":true,"username":"test_bot"}}`), nil
		case "/bot" + token + "/sendMessage":
			var msg struct {
				ChatID int64 `json:"chat_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
				t.Fatal(err)
			}
			sentTo = append(sentTo, msg.ChatID)
			return telegramPollResponse(`{"ok":true}`), nil
		default:
			return nil, errors.New(r.URL.String())
		}
	})
	syncChat := func(bot, raw string, status int) string {
		t.Helper()
		body := fmt.Sprintf(`{"bot_token":%q,"chat_id":%s}`, bot, raw)
		res := bridgeCall(t, h, "POST", "/alerts/sync-telegram", body, status)
		if strings.Contains(res, bot) {
			t.Fatal("sync response leaked the bot token")
		}
		return res
	}
	for _, raw := range []string{"0", `"0"`, "1.5", "1e3", `"+2"`, `"-12x"`, "null", "9223372036854775808"} {
		syncChat(token, raw, 400)
	}
	if verified != 0 {
		t.Fatal("invalid chat IDs reached Telegram")
	}

	for i, tc := range []struct {
		raw string
		id  int64
	}{
		{"750271063", 750271063},
		{`"-1001234567890"`, -1001234567890},
	} {
		body := syncChat(token, tc.raw, 200)
		for _, res := range []string{body, bridgeCall(t, h, "GET", "/alerts", "", 200)} {
			if strings.Contains(res, token) || !strings.Contains(res, `"telegram_enabled":true`) ||
				!strings.Contains(res, `"telegram_bound":true`) || !strings.Contains(res, `"token_configured":true`) ||
				!strings.Contains(res, `"bot_username":"test_bot"`) || !strings.Contains(res, fmt.Sprintf(`"bound_user_id":%d`, tc.id)) {
				t.Fatal("incorrect or unsafe Telegram summary")
			}
		}
		fresh := newTelegramState(srv.svc)
		if err := fresh.load(t.Context()); err != nil || fresh.cfg.PanelURL != bridgeTestURL || fresh.cfg.Token != token ||
			fresh.cfg.UserID != 1 || fresh.cfg.BoundUserID != tc.id || fresh.cfg.BotUsername != "test_bot" || !fresh.cfg.Enabled {
			t.Fatalf("Telegram sync not persisted: %v", err)
		}
		bridgeCall(t, h, "POST", "/alerts/test", "", 200)
		if verified != i+1 || len(sentTo) != i+1 || sentTo[i] != tc.id {
			t.Fatalf("getMe count %d, deliveries %v", verified, sentTo)
		}
		if i == 0 {
			srv.telegram.sessions["private"] = telegramSession{Actor: tc.id, UserID: 1}
			srv.telegram.cfg.Offset = 74
		}
	}
	if len(srv.telegram.sessions) != 0 || srv.telegram.cfg.Offset != 74 {
		t.Fatal("changing chat retained stale permissions or reset polling progress")
	}
	initData := signedTelegramData(token, 750271063, time.Now().Unix())
	auth := httptest.NewRequest("POST", "/api/telegram/auth", strings.NewReader(fmt.Sprintf(`{"init_data":%q}`, initData)))
	bridgeResponse(t, h, auth, 401)
	syncChat(token+"-invalid", `"123"`, 400)
	if srv.telegram.cfg.BoundUserID != -1001234567890 {
		t.Fatal("failed validation changed the binding")
	}
	logs := bridgeCall(t, h, "GET", "/audit", "", 200)
	if strings.Contains(logs, token) || strings.Count(logs, "telegram.bridge_sync") != 2 {
		t.Fatal("unsafe or missing sync audit")
	}
}
