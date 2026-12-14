package main

// The guided Slack setup (Settings > Integrations > Slack). Each step is checked live, and says what to fix:
//  1. Create the app: a link opens Slack's "create from manifest" page with prism's manifest (slackCreateURL).
//  2. Install it to the workspace and paste the bot token (xoxb-): checked with auth.test, which names the workspace
//     and the bot.
//  3. Socket Mode: paste an app-level token (xapp-, connections:write): prism opens its connection and shows when
//     Slack said hello. HTTP: paste the signing secret, and prism shows the request URL; Slack's own requests then
//     show as "last request from Slack".
//  4. Invite @prism to a channel and pick where notifications go (users.conversations lists the channels it is in).
//  5. Send a test message there.
// Tokens and the secret are write-only: saved, never returned or logged.

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type slackChannel struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Private bool   `json:"private"`
}

// slackChannels lists the channels the bot is a member of (users.conversations: public and private, not archived).
func slackChannels(tok string) ([]slackChannel, error) {
	out := []slackChannel{}
	cursor := ""
	for page := 0; page < 10; page++ {
		var res struct {
			Channels []struct {
				ID        string `json:"id"`
				Name      string `json:"name"`
				IsPrivate bool   `json:"is_private"`
			} `json:"channels"`
			Meta struct {
				Next string `json:"next_cursor"`
			} `json:"response_metadata"`
		}
		// form-encoded: users.conversations ignores these in a JSON body (then: public channels only, one page)
		body := url.Values{"types": {"public_channel,private_channel"}, "exclude_archived": {"true"}, "limit": {"200"}}
		if cursor != "" {
			body.Set("cursor", cursor)
		}
		if err := slackAPI(tok, "users.conversations", body, &res); err != nil {
			return nil, err
		}
		for _, c := range res.Channels {
			out = append(out, slackChannel{ID: c.ID, Name: c.Name, Private: c.IsPrivate})
		}
		if cursor = res.Meta.Next; cursor == "" {
			break
		}
	}
	return out, nil
}

// slackFix says what to do about a Slack error code on a bot token call.
func slackFix(err error) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "missing_scope"):
		return msg + ": the app lacks a scope prism needs (an app made from an older manifest). Add channels:read, groups:read and commands under OAuth & Permissions → Bot Token Scopes, then reinstall the app."
	case strings.Contains(msg, "not_in_channel"):
		return msg + ": invite prism to the channel first: /invite @" + slackBotName
	case strings.Contains(msg, "channel_not_found"):
		return msg + ": prism can't see that channel. Invite it there with /invite @" + slackBotName
	case strings.Contains(msg, "invalid_auth"), strings.Contains(msg, "token_revoked"), strings.Contains(msg, "account_inactive"):
		return msg + ": Slack refused the bot token. Paste the current Bot User OAuth Token (OAuth & Permissions)."
	}
	return msg
}

// slackAdminRoutes: the guided setup's steps. Each save checks with Slack (or prism's verifier) first.
func slackAdminRoutes(api registrar) {
	api("GET /api/integrations/slack", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		return slackIntegrationView(), nil
	}))

	// Any of the tokens, the secret and the mode; what is left out keeps its saved value.
	api("PUT /api/integrations/slack", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in struct {
			Mode          string `json:"mode"`
			BotToken      string `json:"bot_token"`
			SigningSecret string `json:"signing_secret"`
			AppToken      string `json:"app_token"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		tok, sec, app := strings.TrimSpace(in.BotToken), strings.TrimSpace(in.SigningSecret), strings.TrimSpace(in.AppToken)
		if in.Mode != "" && in.Mode != slackSocket && in.Mode != slackHTTP {
			return nil, codeErr{400, "mode is socket or http"}
		}
		if tok == "" && sec == "" && app == "" && in.Mode == "" {
			return nil, codeErr{400, "paste the bot token (OAuth & Permissions > Bot User OAuth Token, starts with xoxb-)"}
		}
		var who struct {
			UserID string `json:"user_id"`
			User   string `json:"user"`
			Team   string `json:"team"`
			TeamID string `json:"team_id"`
			URL    string `json:"url"`
		}
		if tok != "" {
			if !strings.HasPrefix(tok, "xoxb-") {
				return nil, codeErr{400, "the bot token starts with xoxb- (OAuth & Permissions > Bot User OAuth Token)"}
			}
			if err := slackAPI(tok, "auth.test", map[string]string{}, &who); err != nil {
				return nil, codeErr{400, "Slack rejected the bot token: " + err.Error()}
			}
		}
		if sec != "" {
			if len(sec) < 16 || strings.ContainsAny(sec, " \t\n") {
				return nil, codeErr{400, "paste the signing secret from Basic Information > App Credentials"}
			}
		}
		if app != "" {
			if !strings.HasPrefix(app, "xapp-") {
				return nil, codeErr{400, "the app-level token starts with xapp- (Basic Information > App-Level Tokens, with the connections:write scope)"}
			}
			if _, err := slackOpenConn(r.Context(), app); err != nil {
				return nil, codeErr{400, slackSocketError(err)}
			}
		}
		err := updateSettings(func(s *Settings) {
			c := &s.Slack
			if in.Mode != "" {
				c.Mode = in.Mode
			}
			if tok != "" {
				c.BotToken, c.BotUserID, c.BotName, c.Team, c.TeamID, c.TeamURL = tok, who.UserID, who.User, who.Team, who.TeamID, who.URL
			}
			if sec != "" {
				c.SigningSecret = sec
			}
			if app != "" {
				c.AppToken = app
			}
		})
		if err != nil {
			return nil, err
		}
		slackSocketSync()
		if c := getSettings().Slack; c.mode() == slackSocket && c.AppToken != "" && c.BotToken != "" {
			slackSocketWait(8 * time.Second) // the setup shows the connection's state as it is now
		}
		return integrationsView(), nil
	}))

	api("DELETE /api/integrations/slack", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		err := updateSettings(func(s *Settings) {
			s.Slack = SlackCfg{}
			s.forgetUnreadableSetting("slack.") // even tokens that can't be decrypted: the right key must not bring Slack back
		})
		slackSocketSync()
		return integrationsView(), err
	}))

	api("GET /api/integrations/slack/channels", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		s := getSettings()
		if s.Slack.BotToken == "" {
			return nil, codeErr{412, "save the bot token first"}
		}
		cs, err := slackChannels(s.Slack.BotToken)
		if err != nil {
			return nil, codeErr{502, slackFix(err)}
		}
		return map[string]any{"channels": cs, "channel": s.AdvisorySlackChannel}, nil
	}))

	// Where notifications go (new security advisories on a main branch): a channel prism is in, by id.
	api("PUT /api/integrations/slack/channel", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in struct {
			Channel string `json:"channel"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		ch := strings.TrimSpace(in.Channel)
		if len(ch) > 80 || strings.ContainsAny(ch, " \t\n<>") {
			return nil, codeErr{400, "pick a channel from the list"}
		}
		if err := updateSettings(func(s *Settings) { s.AdvisorySlackChannel = ch }); err != nil {
			return nil, err
		}
		return slackIntegrationView(), nil
	}))

	api("POST /api/integrations/slack/test", adminOnly(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in struct {
			Channel string `json:"channel"`
		}
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		s := getSettings()
		ch := strings.TrimSpace(in.Channel)
		if ch == "" {
			ch = s.AdvisorySlackChannel
		}
		if s.Slack.BotToken == "" {
			return nil, codeErr{412, "save the bot token first"}
		}
		if ch == "" {
			return nil, codeErr{400, "pick a channel first"}
		}
		text := fmt.Sprintf(":wave: prism is connected. Mention me with a pull request link (`@%s review <PR link>`) or use `%s review <PR link>`.", slackBotName, slackCommand)
		var out struct {
			TS string `json:"ts"`
		}
		if err := slackAPI(s.Slack.BotToken, "chat.postMessage", map[string]any{"channel": ch, "text": text, "unfurl_links": false}, &out); err != nil {
			return nil, codeErr{502, slackFix(err)}
		}
		return map[string]any{"ok": true, "ts": out.TS}, nil
	}))
}
