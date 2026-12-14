package main

import (
	"bytes"
	"encoding/json"
	"log"
	"os"
	"strings"
	"testing"
)

func resetHookStats(t *testing.T) {
	hookStats.Lock()
	hookStats.s = hookStat{}
	hookStats.Unlock()
	t.Cleanup(func() {
		hookStats.Lock()
		hookStats.s = hookStat{}
		hookStats.Unlock()
	})
}

// meHooks is the webhook part of /api/me's integrations health.
type meHooks struct {
	Public  bool          `json:"public"`
	App     bool          `json:"app"`
	Polling string        `json:"polling"`
	Hook    *appHookState `json:"hook"`
}

func webhookHealthOf(t *testing.T, h func(string, string, string) (int, string)) meHooks {
	t.Helper()
	var me struct {
		Integrations struct {
			Webhooks meHooks `json:"webhooks"`
		} `json:"integrations"`
	}
	_, b := h("GET", "/api/me", "")
	if err := json.Unmarshal([]byte(b), &me); err != nil {
		t.Fatalf("/api/me: %s", b)
	}
	return me.Integrations.Webhooks
}

// The GitHub App's webhook is the only one: its secret verifies deliveries for every installed repository, a
// delivery signed with anything else is refused and shows as failing, and the secret is never shown.
func TestWebhookOfTheApp(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	hk, _, _ := hookEnv(t)
	resetHookStats(t)
	resetPolls()
	tok := map[string]string{"X-Token": "tok"}
	h := func(method, path, body string) (int, string) {
		w := do(t, hk, method, path, body, tok)
		return w.Code, w.Body.String()
	}
	updateSettings(func(s *Settings) { s.BaseURL = "https://prism.example.com"; s.GitHubApp.HookActive = true })

	ping := `{"zen":"Keep it simple.","hook_id":1,"hook":{"type":"App"},"repository":{"full_name":"acme/api"}}`
	if code, _ := ghEvent(t, hk, "an-old-secret", "ping", ping); code != 401 {
		t.Fatalf("bad ping: %d", code)
	}
	if v := webhookHealthOf(t, h); v.Hook == nil || !v.Hook.Failing {
		t.Fatalf("after a bad ping: %+v", v)
	}
	if code, b := ghEvent(t, hk, testAppSecret, "ping", ping); code != 200 {
		t.Fatalf("ping: %d %s", code, b)
	}
	v := webhookHealthOf(t, h)
	if !v.Public || !v.App || v.Hook == nil || v.Hook.Failing || v.Hook.LastEvent != "ping" || v.Hook.LastDelivery == "" || !strings.Contains(v.Polling, "every 6 hours") {
		t.Fatalf("after the ping: %+v %+v", v, v.Hook)
	}
	if !webhookLive("acme", "api") {
		t.Error("liveness for polling")
	}
	// the manual per-repository webhook setup is gone
	for _, p := range []string{"/api/integrations/webhooks", "/api/integrations/webhook-secret"} {
		if code, _ := h("POST", p, `{"target":"acme/api"}`); code == 200 {
			t.Errorf("%s still answers", p)
		}
	}
	// the secret is write-only
	for _, path := range []string{"/api/integrations", "/api/settings", "/api/me", "/api/github-app"} {
		if _, b := h("GET", path, ""); strings.Contains(b, testAppSecret) {
			t.Errorf("%s shows the webhook secret", path)
		}
	}
	if strings.Contains(logs.String(), testAppSecret) {
		t.Error("the log shows the webhook secret")
	}
	// without the App's secret nothing is verified
	updateSettings(func(s *Settings) { s.GitHubApp.WebhookSecret = "" })
	if code, _ := ghEvent(t, hk, testAppSecret, "ping", ping); code != 404 {
		t.Errorf("no App webhook: %d", code)
	}
}

// Without a public URL GitHub can't deliver: prism polls, and says so.
func TestWebhookNotPublic(t *testing.T) {
	hk, _, _ := hookEnv(t)
	resetHookStats(t)
	updateSettings(func(s *Settings) { s.BaseURL = "" })
	h := func(method, path, body string) (int, string) {
		w := do(t, hk, method, path, body, map[string]string{"X-Token": "tok"})
		return w.Code, w.Body.String()
	}
	v := webhookHealthOf(t, h)
	if v.Public || v.App || v.Hook == nil || v.Hook.CanTurnOn || !strings.Contains(v.Polling, "every 15 minutes") {
		t.Fatalf("not public: %+v %+v", v, v.Hook)
	}
}
