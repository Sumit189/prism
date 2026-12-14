package main

// Slack's Socket Mode (docs.slack.dev, "Using Socket Mode"): prism dials out to Slack, so Slack needs no way in.
//
//   - apps.connections.open, with the app-level token (xapp-…, scope connections:write), answers a one-time wss:// URL.
//   - Slack's first message on it is "hello". Then each event comes in an envelope ({envelope_id, type, payload}):
//     events_api (the same payload as the HTTP Events API), slash_commands (the command's fields) or interactive.
//     prism acknowledges each at once by sending {"envelope_id": …} back (a slash command's answer rides along as
//     its payload); Slack retries what isn't acknowledged within a few seconds, and a retried event is handled once
//     (its event_id, slackEventsAPI; a command's envelope_id).
//   - Slack ends connections now and then: a "disconnect" message (warning, refresh_requested) or a closed socket.
//     prism opens a new one at once after a disconnect message, else after a backoff (1s, 2s, 4s… at most a minute).
//     link_disabled means Socket Mode was switched off in the app's settings: an error the settings page shows.
//
// One connection per prism process (slackSock), running while Slack is set up in Socket Mode; saving or removing the
// tokens restarts or stops it (slackSocketSync). The connection is authenticated by TLS and the app token, so its
// envelopes carry no signature to check. The tokens never reach a log: errors name Slack's error code only.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// slackConnStatus is how the Socket Mode connection is doing, for Settings and /api/me.
type slackConnStatus struct {
	State      string `json:"state"` // off | connecting | connected | reconnecting | error
	Error      string `json:"error,omitempty"`
	Since      string `json:"since,omitempty"` // when it got to this state
	LastEvent  string `json:"last_event_at,omitempty"`
	Reconnects int    `json:"reconnects"`
}

var slackSock = struct {
	sync.Mutex
	st     slackConnStatus
	token  string // the app token the running loop uses ("" = none running)
	cancel context.CancelFunc
	done   chan struct{} // closed when the running loop has returned
	gen    int           // which loop may write st: a stopped one's last words are ignored
	hellos int           // connections of this loop that Slack said hello on
}{st: slackConnStatus{State: "off"}}

// Knobs tests turn: how long to wait before reconnecting, how often to ping, and how long an acknowledgement may take.
var (
	slackBackoff = func(attempt int) time.Duration {
		d := time.Second << min(attempt, 6) // 1s, 2s, 4s … 64s
		d = min(d, time.Minute)
		return d/2 + time.Duration(rand.Int64N(int64(d/2)+1)) // half to all of it: many prisms don't come back at once
	}
	slackPingEvery = 30 * time.Second
	slackAckWithin = 3 * time.Second
)

// slackSocketStatus is the connection's state now.
func slackSocketStatus() slackConnStatus {
	slackSock.Lock()
	defer slackSock.Unlock()
	return slackSock.st
}

func slackSetState(gen int, state, errMsg string) {
	slackSock.Lock()
	defer slackSock.Unlock()
	if gen != slackSock.gen {
		return
	}
	if state == "connected" {
		if slackSock.hellos > 0 {
			slackSock.st.Reconnects++
		}
		slackSock.hellos++
	}
	if slackSock.st.State != state || slackSock.st.Error != errMsg {
		slackSock.st.Since = time.Now().UTC().Format(time.RFC3339)
	}
	slackSock.st.State, slackSock.st.Error = state, errMsg
}

func slackNoteEvent(gen int) {
	slackSock.Lock()
	defer slackSock.Unlock()
	if gen == slackSock.gen {
		slackSock.st.LastEvent = time.Now().UTC().Format(time.RFC3339)
	}
}

// slackSyncMu: one start or stop of the connection at a time.
var slackSyncMu sync.Mutex

// slackSocketSync starts, restarts or stops the connection to match the settings: running while Slack is set up in
// Socket Mode with both tokens, on the app token saved.
func slackSocketSync() {
	slackSyncMu.Lock()
	defer slackSyncMu.Unlock()
	c := getSettings().Slack
	want := ""
	if c.mode() == slackSocket && c.AppToken != "" && c.BotToken != "" {
		want = c.AppToken
	}
	slackSock.Lock()
	same := want == slackSock.token && (want == "") == (slackSock.cancel == nil)
	slackSock.Unlock()
	if same {
		return
	}
	slackStop()
	if want == "" {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	slackSock.Lock()
	slackSock.gen++
	gen := slackSock.gen
	slackSock.token, slackSock.cancel, slackSock.done, slackSock.hellos = want, cancel, done, 0
	slackSock.st = slackConnStatus{State: "connecting", Since: time.Now().UTC().Format(time.RFC3339)}
	slackSock.Unlock()
	go func() {
		defer close(done)
		slackSocketRun(ctx, want, gen)
	}()
}

// slackStop ends the running loop, if any, and waits until it has returned. The caller holds slackSyncMu.
func slackStop() {
	slackSock.Lock()
	cancel, done := slackSock.cancel, slackSock.done
	slackSock.gen++ // whatever the old loop still says is ignored
	slackSock.token, slackSock.cancel, slackSock.done = "", nil, nil
	slackSock.st = slackConnStatus{State: "off"}
	slackSock.Unlock()
	if cancel != nil {
		cancel()
		select { // it returns at once unless it is waiting on Slack's API (which has its own timeout)
		case <-done:
		case <-time.After(10 * time.Second):
		}
	}
}

// slackSocketWait waits up to d for the connection to be up (or to fail), for the setup's live check.
func slackSocketWait(d time.Duration) slackConnStatus {
	end := time.Now().Add(d)
	for {
		st := slackSocketStatus()
		if st.State == "connected" || st.State == "error" || st.State == "off" || time.Now().After(end) {
			return st
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// slackOpenConn asks Slack for a Socket Mode URL with the app-level token. A variable so tests answer it.
var slackOpenConn = func(ctx context.Context, appToken string) (string, error) {
	var out struct {
		URL string `json:"url"`
	}
	if err := slackAPI(appToken, "apps.connections.open", map[string]any{}, &out); err != nil {
		return "", err
	}
	if !strings.HasPrefix(out.URL, "wss://") && !strings.HasPrefix(out.URL, "ws://") {
		return "", errors.New("slack apps.connections.open: no WebSocket URL in the answer")
	}
	return out.URL, nil
}

// slackFatal: an error a reconnect won't fix until an admin changes something (the token, the app's settings).
func slackFatal(err error) bool {
	if err == nil {
		return false
	}
	for _, code := range []string{"invalid_auth", "not_authed", "account_inactive", "token_revoked", "missing_scope", "not_allowed_token_type", "link_disabled", "invalid_token"} {
		if strings.Contains(err.Error(), code) {
			return true
		}
	}
	return false
}

// slackSocketError says what an admin does about a connection error.
func slackSocketError(err error) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "link_disabled"):
		return "Socket Mode is off in the Slack app: turn it on under Settings → Socket Mode, or switch prism to HTTP."
	case strings.Contains(msg, "not_allowed_token_type"):
		return "That isn't an app-level token: create one under Basic Information → App-Level Tokens (starts with xapp-)."
	case strings.Contains(msg, "missing_scope"):
		return "The app-level token lacks connections:write: create a new one with that scope under Basic Information → App-Level Tokens."
	case strings.Contains(msg, "invalid_auth"), strings.Contains(msg, "not_authed"), strings.Contains(msg, "token_revoked"), strings.Contains(msg, "invalid_token"), strings.Contains(msg, "account_inactive"):
		return "Slack refused the app-level token: paste a current one from Basic Information → App-Level Tokens."
	}
	return msg
}

// slackSocketRun keeps one connection up until ctx ends.
func slackSocketRun(ctx context.Context, appToken string, gen int) {
	attempt := 0
	for ctx.Err() == nil {
		reason, hello, err := slackSocketOnce(ctx, appToken, gen)
		if ctx.Err() != nil {
			return
		}
		switch {
		case reason == "link_disabled":
			err = errors.New("link_disabled")
		case reason != "": // warning, refresh_requested: Slack wants a new connection, now
			attempt = 0
			slackSetState(gen, "reconnecting", "")
			continue
		}
		if hello {
			attempt = 0 // it worked: the next try starts again from a short wait
		}
		attempt++
		if err != nil && slackFatal(err) {
			slackSetState(gen, "error", slackSocketError(err))
			log.Printf("slack socket mode: %s", slackSocketError(err))
		} else {
			why := ""
			if err != nil {
				why = err.Error()
			}
			slackSetState(gen, "reconnecting", why)
		}
		wait := slackBackoff(attempt)
		if slackFatal(err) {
			wait = max(wait, slackBackoff(6)) // the admin has to act: don't keep asking Slack
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// slackEnvelope is one Socket Mode message.
type slackEnvelope struct {
	Type         string          `json:"type"`
	EnvelopeID   string          `json:"envelope_id"`
	Reason       string          `json:"reason"` // disconnect
	Payload      json.RawMessage `json:"payload"`
	RetryAttempt int             `json:"retry_attempt"`
}

// slackSocketOnce opens one connection and reads it until it ends: reason is a disconnect message's reason, hello
// whether Slack said hello (the connection worked).
func slackSocketOnce(ctx context.Context, appToken string, gen int) (reason string, hello bool, err error) {
	octx, cancel := context.WithTimeout(ctx, 15*time.Second)
	u, err := slackOpenConn(octx, appToken)
	if err != nil {
		cancel()
		return "", false, err
	}
	hc := *httpc
	hc.Timeout = 0 // the dial has its own deadline (octx); the connection lives for hours
	c, _, err := websocket.Dial(octx, u, &websocket.DialOptions{HTTPClient: &hc})
	cancel()
	if err != nil {
		return "", false, fmt.Errorf("connecting to Slack: %w", err)
	}
	defer c.CloseNow()
	c.SetReadLimit(4 << 20)
	cctx, stop := context.WithCancel(ctx)
	defer stop()
	go func() { // a connection that went quiet without closing is noticed by its pings going unanswered
		t := time.NewTicker(slackPingEvery)
		defer t.Stop()
		for {
			select {
			case <-cctx.Done():
				return
			case <-t.C:
				pctx, pc := context.WithTimeout(cctx, 15*time.Second)
				err := c.Ping(pctx)
				pc()
				if err != nil && cctx.Err() == nil {
					c.CloseNow()
					return
				}
			}
		}
	}()
	for {
		_, data, err := c.Read(cctx)
		if err != nil {
			if ctx.Err() == nil && websocket.CloseStatus(err) == -1 {
				return "", hello, fmt.Errorf("the connection to Slack closed: %v", err)
			}
			return "", hello, nil
		}
		var env slackEnvelope
		if json.Unmarshal(data, &env) != nil {
			continue
		}
		switch env.Type {
		case "hello":
			hello = true
			slackSetState(gen, "connected", "")
			continue
		case "disconnect": // the new connection opens at once; this one is dropped without waiting on a goodbye
			return env.Reason, hello, nil
		}
		if env.EnvelopeID == "" {
			continue
		}
		ack := map[string]any{"envelope_id": env.EnvelopeID}
		if p := slackDispatch(env); p != nil {
			ack["payload"] = p
		}
		b, _ := json.Marshal(ack)
		wctx, wc := context.WithTimeout(cctx, slackAckWithin)
		err = c.Write(wctx, websocket.MessageText, b)
		wc()
		if err != nil {
			return "", hello, fmt.Errorf("acknowledging to Slack: %v", err)
		}
		slackNoteEvent(gen)
	}
}

// slackDispatch hands an envelope to the handlers the HTTP mode uses, and returns what its acknowledgement carries
// (a slash command's answer), or nil. It returns at once: the work runs in the background.
func slackDispatch(env slackEnvelope) any {
	switch env.Type {
	case "events_api":
		slackEventsAPI(env.Payload)
	case "slash_commands":
		if !firstTime("slackenv:" + env.EnvelopeID) {
			return nil // acknowledged again, run once
		}
		var c struct {
			Command   string `json:"command"`
			Text      string `json:"text"`
			UserID    string `json:"user_id"`
			ChannelID string `json:"channel_id"`
			TeamID    string `json:"team_id"`
		}
		if json.Unmarshal(env.Payload, &c) != nil {
			return nil
		}
		return slackSlash(slashCmd{Command: c.Command, Text: c.Text, User: c.UserID, Channel: c.ChannelID, Team: c.TeamID})
	}
	return nil // interactive and anything new: acknowledged, nothing to do
}

// slackSocketStart starts the connection at startup when Slack is set up in Socket Mode.
func slackSocketStart() { slackSocketSync() }
