package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// slackSign is Slack's request signature, as Slack sends it: v0=HMAC-SHA256(secret, "v0:<ts>:<body>").
func slackSign(secret, ts string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("v0:" + ts + ":" + string(body)))
	return "v0=" + hex.EncodeToString(mac.Sum(nil))
}

// users.conversations reads its arguments only form-encoded: in a JSON body Slack ignores types, limit and cursor.
func TestSlackChannelsFormEncoded(t *testing.T) {
	var forms []url.Values
	old := slackAPI
	slackAPI = func(token, method string, body, out any) error {
		f, ok := body.(url.Values)
		if method != "users.conversations" || !ok {
			t.Fatalf("%s with %T", method, body)
		}
		forms = append(forms, f)
		next := ""
		if len(forms) == 1 {
			next = "page2"
		}
		return json.Unmarshal([]byte(`{"ok":true,"channels":[{"id":"C`+fmt.Sprint(len(forms))+`","name":"x"}],"response_metadata":{"next_cursor":"`+next+`"}}`), out)
	}
	t.Cleanup(func() { slackAPI = old })
	cs, err := slackChannels("xoxb-t")
	if err != nil || len(cs) != 2 || len(forms) != 2 || forms[0].Get("types") != "public_channel,private_channel" || forms[1].Get("cursor") != "page2" {
		t.Fatalf("channels %+v %v, forms %v", cs, err, forms)
	}
	req, err := slackHTTPRequest("xoxb-t", "users.conversations", forms[0])
	if err != nil || req.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
		t.Fatalf("request: %v %v", err, req.Header)
	}
	b, _ := io.ReadAll(req.Body)
	if v, _ := url.ParseQuery(string(b)); v.Get("limit") != "200" || v.Get("exclude_archived") != "true" {
		t.Fatalf("form body: %s", b)
	}
	if req, _ := slackHTTPRequest("xoxb-t", "chat.postMessage", map[string]any{"text": "hi"}); !strings.HasPrefix(req.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("JSON methods: %v", req.Header)
	}
}

func TestSlackManifestModes(t *testing.T) {
	req := "https://prism.example.com/hooks/slack"
	for _, mode := range []string{slackSocket, slackHTTP} {
		var m struct {
			Display  map[string]any `json:"display_information"`
			Features struct {
				Bot   map[string]any   `json:"bot_user"`
				Slash []map[string]any `json:"slash_commands"`
			} `json:"features"`
			OAuth struct {
				Scopes struct {
					Bot []string `json:"bot"`
				} `json:"scopes"`
			} `json:"oauth_config"`
			Settings struct {
				Events struct {
					URL    string   `json:"request_url"`
					Events []string `json:"bot_events"`
				} `json:"event_subscriptions"`
				Socket   bool `json:"socket_mode_enabled"`
				Rotation bool `json:"token_rotation_enabled"`
			} `json:"settings"`
		}
		text := slackManifestText(mode, req)
		if err := json.Unmarshal([]byte(text), &m); err != nil {
			t.Fatalf("%s: manifest isn't JSON: %v\n%s", mode, err, text)
		}
		if m.Display["name"] != "prism" || m.Features.Bot["display_name"] != "prism" || m.Display["background_color"] == nil || m.Display["description"] == nil {
			t.Errorf("%s: names: %+v %+v", mode, m.Display, m.Features.Bot)
		}
		want := []string{"app_mentions:read", "channels:read", "chat:write", "commands", "groups:read", "reactions:write"}
		if got := slices.Sorted(slices.Values(m.OAuth.Scopes.Bot)); !slices.Equal(got, want) {
			t.Errorf("%s: scopes %v, want %v", mode, got, want)
		}
		if !slices.Equal(m.Settings.Events.Events, []string{"app_mention"}) {
			t.Errorf("%s: events %v", mode, m.Settings.Events.Events)
		}
		if len(m.Features.Slash) != 1 || m.Features.Slash[0]["command"] != "/prism" {
			t.Errorf("%s: slash commands %v", mode, m.Features.Slash)
		}
		switch mode {
		case slackSocket:
			if !m.Settings.Socket || strings.Contains(text, "request_url") || m.Features.Slash[0]["url"] != nil {
				t.Errorf("socket mode manifest: socket=%v, has URLs:\n%s", m.Settings.Socket, text)
			}
		case slackHTTP:
			if m.Settings.Socket || m.Settings.Events.URL != req || m.Features.Slash[0]["url"] != req {
				t.Errorf("http manifest: socket=%v url=%q slash=%v", m.Settings.Socket, m.Settings.Events.URL, m.Features.Slash[0]["url"])
			}
		}
		if m.Settings.Rotation {
			t.Errorf("%s: token rotation on", mode)
		}

		// the create link carries the same manifest, URL-encoded, and stays well under URL length limits
		link := slackCreateURL(mode, req+strings.Repeat("x", 200))
		u, err := url.Parse(link)
		if err != nil || u.Host != "api.slack.com" || u.Path != "/apps" || u.Query().Get("new_app") != "1" {
			t.Fatalf("%s: create link %q", mode, link)
		}
		var back map[string]any
		if err := json.Unmarshal([]byte(u.Query().Get("manifest_json")), &back); err != nil {
			t.Fatalf("%s: manifest_json doesn't decode: %v", mode, err)
		}
		if back["settings"].(map[string]any)["socket_mode_enabled"] != (mode == slackSocket) {
			t.Errorf("%s: decoded manifest differs", mode)
		}
		if len(link) > 4000 || strings.ContainsAny(link, " \"{}") {
			t.Errorf("%s: create link not encoded or too long (%d): %s", mode, len(link), link)
		}
	}
}

func TestSlackModeDefault(t *testing.T) {
	authServer(t)
	for _, c := range []struct {
		base, want string
	}{{"", slackSocket}, {"http://127.0.0.1:4517", slackSocket}, {"https://prism.internal", slackSocket}, {"https://10.0.0.4", slackSocket},
		{"http://prism.example.com", slackSocket}, {"https://prism.example.com", slackHTTP}} {
		if err := updateSettings(func(s *Settings) { s.BaseURL = c.base }); err != nil {
			t.Fatal(err)
		}
		if got := (SlackCfg{}).mode(); got != c.want {
			t.Errorf("base %q: mode %s, want %s", c.base, got, c.want)
		}
	}
	if (SlackCfg{SigningSecret: "x"}).mode() != slackHTTP || (SlackCfg{AppToken: "x"}).mode() != slackSocket || (SlackCfg{Mode: slackSocket, SigningSecret: "x"}).mode() != slackSocket {
		t.Error("saved mode not followed")
	}
}

// fakeSlackWS is Slack's Socket Mode end: apps.connections.open answers its URL, and each connection is handed to
// the test.
type fakeSlackWS struct {
	srv   *httptest.Server
	conns chan *wsPeer
	opens atomic.Int32
}

type wsPeer struct {
	t    *testing.T
	c    *websocket.Conn
	done chan struct{}
}

func newFakeSlackWS(t *testing.T) *fakeSlackWS {
	f := &fakeSlackWS{conns: make(chan *wsPeer, 16)}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		p := &wsPeer{t: t, c: c, done: make(chan struct{})}
		f.conns <- p
		select {
		case <-p.done:
		case <-r.Context().Done():
		}
		c.CloseNow()
	}))
	oldOpen, oldBack := slackOpenConn, slackBackoff
	slackOpenConn = func(ctx context.Context, tok string) (string, error) {
		f.opens.Add(1)
		if tok != "xapp-good-app-token" {
			return "", errors.New("slack apps.connections.open: invalid_auth")
		}
		return "ws" + strings.TrimPrefix(f.srv.URL, "http"), nil
	}
	slackBackoff = func(int) time.Duration { return 20 * time.Millisecond }
	t.Cleanup(func() {
		slackSocketStop()
		f.srv.CloseClientConnections()
		f.srv.Close()
		slackOpenConn, slackBackoff = oldOpen, oldBack
	})
	return f
}

func (f *fakeSlackWS) next(t *testing.T) *wsPeer {
	t.Helper()
	select {
	case p := <-f.conns:
		return p
	case <-time.After(5 * time.Second):
		t.Fatal("prism didn't connect")
	}
	return nil
}

func (p *wsPeer) send(v any) {
	p.t.Helper()
	b, _ := json.Marshal(v)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := p.c.Write(ctx, websocket.MessageText, b); err != nil {
		p.t.Fatalf("send: %v", err)
	}
}

// ack reads prism's next message, which must come within the 3 seconds Slack allows.
func (p *wsPeer) ack() map[string]any {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, b, err := p.c.Read(ctx)
	if err != nil {
		p.t.Fatalf("no acknowledgement: %v", err)
	}
	var m map[string]any
	json.Unmarshal(b, &m)
	return m
}

func TestSlackSocketMode(t *testing.T) {
	h, spy, launched := slackEnv(t)
	f := newFakeSlackWS(t)
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	tok := map[string]string{"X-Token": "tok"}

	if w := do(t, h, "PUT", "/api/integrations/slack", `{"mode":"socket","app_token":"xoxb-not-an-app-token"}`, tok); w.Code != 400 || !strings.Contains(w.Body.String(), "xapp-") {
		t.Fatalf("a bot token as app token: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "PUT", "/api/integrations/slack", `{"mode":"socket","app_token":"xapp-bad-app-token"}`, tok); w.Code != 400 || !strings.Contains(w.Body.String(), "refused the app-level token") {
		t.Fatalf("a bad app token: %d %s", w.Code, w.Body)
	}
	// saving starts the connection; the route answers once Slack said hello (or a few seconds passed)
	saved := make(chan string, 1)
	go func() {
		w := do(t, h, "PUT", "/api/integrations/slack", `{"mode":"socket","app_token":"xapp-good-app-token"}`, tok)
		saved <- fmt.Sprint(w.Code, " ", w.Body.String())
	}()
	p := f.next(t)
	p.send(map[string]any{"type": "hello", "num_connections": 1})
	out := <-saved
	if !strings.HasPrefix(out, "200") || !strings.Contains(out, `"state":"connected"`) || strings.Contains(out, "xapp-good") || strings.Contains(out, "xoxb-good") {
		t.Fatalf("save: %s", out)
	}

	// an events_api envelope: acknowledged by its envelope_id, handled once even when Slack delivers it again
	ev := json.RawMessage(`{"type":"event_callback","event_id":"Ev1","event":{"type":"app_mention","user":"U1","text":"<@UBOT> review <https://github.com/acme/api/pull/7>","channel":"C1","ts":"2.2"}}`)
	p.send(map[string]any{"type": "events_api", "envelope_id": "env-1", "payload": ev, "accepts_response_payload": false})
	if a := p.ack(); a["envelope_id"] != "env-1" {
		t.Fatalf("ack: %v", a)
	}
	p.send(map[string]any{"type": "events_api", "envelope_id": "env-2", "payload": ev, "retry_attempt": 1, "retry_reason": "timeout"})
	if a := p.ack(); a["envelope_id"] != "env-2" {
		t.Fatalf("ack of the redelivery: %v", a)
	}
	waitFor(t, "the review", func() bool { return strings.Contains(spy.texts(), "Reviewing <https://github.com/acme/api/pull/7") })
	time.Sleep(50 * time.Millisecond)
	if len(*launched) != 1 || (*launched)[0].Trigger.Slack.ThreadTS != "2.2" {
		t.Fatalf("launched %d reviews: %+v", len(*launched), *launched)
	}

	// a slash command: its answer rides on the acknowledgement
	p.send(map[string]any{"type": "slash_commands", "envelope_id": "env-3", "payload": map[string]any{"command": "/prism", "text": "review https://github.com/acme/api/pull/8 quick", "user_id": "U1", "channel_id": "C9"}})
	a := p.ack()
	if a["envelope_id"] != "env-3" || !strings.Contains(fmt.Sprint(a["payload"]), "On it") {
		t.Fatalf("slash ack: %v", a)
	}
	waitFor(t, "the slash command's review", func() bool { return strings.Contains(spy.texts(), "Reviewing <https://github.com/acme/api/pull/8") })
	if (*launched)[1].Depth != "quick" || (*launched)[1].Trigger.Slack.Channel != "C9" {
		t.Fatalf("slash launch: %+v", (*launched)[1])
	}
	// interactive: acknowledged, nothing else
	p.send(map[string]any{"type": "interactive", "envelope_id": "env-4", "payload": map[string]any{"type": "block_actions"}})
	if a := p.ack(); a["envelope_id"] != "env-4" || a["payload"] != nil {
		t.Fatalf("interactive ack: %v", a)
	}

	// Slack asks for a new connection: prism opens one at once
	opens := f.opens.Load()
	p.send(map[string]any{"type": "disconnect", "reason": "refresh_requested"})
	p2 := f.next(t)
	p2.send(map[string]any{"type": "hello"})
	waitFor(t, "connected again", func() bool { return slackSocketStatus().State == "connected" })
	if f.opens.Load() != opens+1 {
		t.Fatalf("opens %d -> %d", opens, f.opens.Load())
	}
	// the connection drops without a word: prism reconnects after its backoff
	close(p2.done)
	p3 := f.next(t)
	p3.send(map[string]any{"type": "hello"})
	waitFor(t, "connected after a drop", func() bool { st := slackSocketStatus(); return st.State == "connected" && st.Reconnects >= 2 })

	// the health line and the settings view never carry a token
	me := do(t, h, "GET", "/api/me", "", tok).Body.String()
	if !strings.Contains(me, `"mode":"socket"`) || !strings.Contains(me, `"state":"connected"`) {
		t.Errorf("/api/me health: %s", me)
	}
	for _, path := range []string{"/api/integrations", "/api/integrations/slack", "/api/me", "/api/settings"} {
		if b := do(t, h, "GET", path, "", tok).Body.String(); strings.Contains(b, "xapp-good") || strings.Contains(b, "xoxb-good") || strings.Contains(b, "0123456789abcdef0123") {
			t.Errorf("%s shows a secret", path)
		}
	}
	if strings.Contains(logs.String(), "xapp-") || strings.Contains(logs.String(), "xoxb-good") {
		t.Errorf("a token reached the log:\n%s", logs.String())
	}

	// removing Slack ends the connection
	close(p3.done)
	do(t, h, "DELETE", "/api/integrations/slack", "", tok)
	if st := slackSocketStatus(); st.State != "off" {
		t.Fatalf("after removing: %+v", st)
	}
}

func TestSlackSocketBadToken(t *testing.T) {
	authServer(t)
	newFakeSlackWS(t)
	if err := updateSettings(func(s *Settings) {
		s.Slack = SlackCfg{Mode: slackSocket, BotToken: "xoxb-good-token-123", AppToken: "xapp-revoked"}
	}); err != nil {
		t.Fatal(err)
	}
	slackSocketSync()
	waitFor(t, "the error state", func() bool { return slackSocketStatus().State == "error" })
	if st := slackSocketStatus(); !strings.Contains(st.Error, "refused the app-level token") || strings.Contains(st.Error, "xapp-") {
		t.Fatalf("status: %+v", st)
	}
}

func TestSlackSigningSecretStep(t *testing.T) {
	h, spy, launched := slackEnv(t)
	tok := map[string]string{"X-Token": "tok"}
	if w := do(t, h, "PUT", "/api/integrations/slack", `{"signing_secret":"short"}`, tok); w.Code != 400 {
		t.Fatalf("short secret saved: %d", w.Code)
	}
	// a slash command over HTTP: signed like events, form-encoded, answered at once
	form := url.Values{"command": {"/prism"}, "text": {"review <https://github.com/acme/api/pull/5>"}, "user_id": {"U2"}, "channel_id": {"C5"}}.Encode()
	ts := fmt.Sprint(time.Now().Unix())
	w := do(t, h, "POST", "/hooks/slack", form, map[string]string{"Content-Type": "application/x-www-form-urlencoded", "X-Slack-Request-Timestamp": ts,
		"X-Slack-Signature": slackSign("0123456789abcdef0123", ts, []byte(form))})
	if w.Code != 200 || !strings.Contains(w.Body.String(), "On it") {
		t.Fatalf("slash over HTTP: %d %s", w.Code, w.Body)
	}
	waitFor(t, "its review", func() bool { return strings.Contains(spy.texts(), "Reviewing <https://github.com/acme/api/pull/5") })
	if len(*launched) != 1 || (*launched)[0].Trigger.Slack.Channel != "C5" {
		t.Fatalf("launched: %+v", *launched)
	}
	w = do(t, h, "POST", "/hooks/slack", form, map[string]string{"Content-Type": "application/x-www-form-urlencoded", "X-Slack-Request-Timestamp": ts, "X-Slack-Signature": "v0=00"})
	if w.Code != 401 {
		t.Fatalf("unsigned command: %d", w.Code)
	}
	v := do(t, h, "GET", "/api/integrations/slack", "", tok).Body.String()
	if !strings.Contains(v, `"last_request_at"`) || !strings.Contains(v, `"mode":"http"`) {
		t.Errorf("view: %s", v)
	}
}

func TestSlackChannelsAndTestMessage(t *testing.T) {
	h, spy, _ := slackEnv(t)
	tok := map[string]string{"X-Token": "tok"}
	old := slackAPI
	slackAPI = func(token, method string, body, out any) error {
		switch method {
		case "users.conversations":
			return json.Unmarshal([]byte(`{"ok":true,"channels":[{"id":"C1","name":"eng","is_private":false},{"id":"G2","name":"sec","is_private":true}],"response_metadata":{"next_cursor":""}}`), out)
		case "chat.postMessage":
			if m := body.(map[string]any); m["channel"] == "C404" {
				return fmt.Errorf("slack chat.postMessage: not_in_channel")
			}
		}
		return old(token, method, body, out)
	}
	t.Cleanup(func() { slackAPI = old })
	w := do(t, h, "GET", "/api/integrations/slack/channels", "", tok)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"name":"sec","private":true`) {
		t.Fatalf("channels: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "PUT", "/api/integrations/slack/channel", `{"channel":"C1"}`, tok); w.Code != 200 || getSettings().AdvisorySlackChannel != "C1" {
		t.Fatalf("pick channel: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "POST", "/api/integrations/slack/test", `{}`, tok); w.Code != 200 || !strings.Contains(spy.texts(), "prism is connected") {
		t.Fatalf("test message: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "POST", "/api/integrations/slack/test", `{"channel":"C404"}`, tok); w.Code != 502 || !strings.Contains(w.Body.String(), "/invite @prism") {
		t.Fatalf("test message to a channel prism isn't in: %d %s", w.Code, w.Body)
	}
}
