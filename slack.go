package main

// Slack: "@prism review <PR link> [quick|standard]" in a channel (or a thread), or "/prism review <PR link>", starts an
// on-demand review of a listed repository and answers in the thread: right away, then with the result and links when
// it finishes. In Slack prism is called by mentioning its Slack app (an app_mention event) or with its slash command;
// "@<app>" is GitHub's trigger (hooks.go), and Slack sends nothing for it.
//
// Each team brings its own Slack app (nothing passes through anyone else's): prism offers its manifest, and a link
// that opens Slack's "create an app from a manifest" page with it filled in (slackCreateURL). Slack reaches prism one
// of two ways (SlackCfg.Mode):
//   - Socket Mode (slack_socket.go): prism dials out to Slack with the app-level token and Slack sends events over that
//     connection. Nothing has to reach prism, so it works on a laptop or behind a firewall. The default when prism's
//     public URL isn't public (reach.go).
//   - HTTP: Slack posts events and commands to <public URL>/hooks/slack, signed with the app's signing secret.
// Both hand what Slack sent to the same handlers (slackEventsAPI, slackSlash).

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// SlackCfg is the team's Slack app as an admin connected it. The tokens and the secret are written by the admin API
// and never returned by it.
type SlackCfg struct {
	Mode          string `json:"mode,omitempty"`           // socket | http; "" = from what is saved (mode)
	BotToken      string `json:"bot_token,omitempty"`      // xoxb-…
	SigningSecret string `json:"signing_secret,omitempty"` // from Basic Information (HTTP mode)
	AppToken      string `json:"app_token,omitempty"`      // xapp-… with connections:write (Socket Mode)
	BotUserID     string `json:"bot_user_id,omitempty"`
	BotName       string `json:"bot_name,omitempty"`
	Team          string `json:"team,omitempty"`
	TeamID        string `json:"team_id,omitempty"` // the workspace the app is installed in: events from any other are ignored
	TeamURL       string `json:"team_url,omitempty"`
}

// slackForeignTeam: a request from a workspace other than the one prism's Slack app was connected in (a shared
// channel's other side, or another workspace the app was installed to). Unknown on either side: not refused.
func slackForeignTeam(teams ...string) bool {
	want := getSettings().Slack.TeamID
	if want == "" {
		return false
	}
	for _, t := range teams {
		if t != "" && t != want {
			return true
		}
	}
	return false
}

// slackModes are the two ways Slack reaches prism.
const (
	slackSocket = "socket"
	slackHTTP   = "http"
)

// slackDefaultMode is the mode a new Slack app gets: HTTP when Slack can reach prism's public URL over https, else
// Socket Mode.
func slackDefaultMode() string {
	if publicHTTPS() {
		return slackHTTP
	}
	return slackSocket
}

// mode is how Slack reaches prism: as the admin chose, else as what is saved says (an app token is Socket Mode, a
// signing secret alone is HTTP, as before Socket Mode), else the default.
func (c SlackCfg) mode() string {
	switch {
	case c.Mode == slackSocket || c.Mode == slackHTTP:
		return c.Mode
	case c.AppToken != "":
		return slackSocket
	case c.SigningSecret != "":
		return slackHTTP
	}
	return slackDefaultMode()
}

// ready: prism can hear from Slack and answer: a bot token, and the mode's own credential.
func (c SlackCfg) ready() bool {
	if c.BotToken == "" {
		return false
	}
	if c.mode() == slackSocket {
		return c.AppToken != ""
	}
	return c.SigningSecret != ""
}

// slackIntegrationView is the Slack part of the integrations page: what is saved (never the tokens), the manifest
// and create link for each mode, and how the connection is doing.
func slackIntegrationView() any {
	s := getSettings()
	c := s.Slack
	base := s.publicBase()
	reqURL := base + "/hooks/slack"
	man := map[string]string{}
	create := map[string]string{}
	for _, m := range []string{slackSocket, slackHTTP} {
		man[m] = slackManifestText(m, reqURL)
		create[m] = slackCreateURL(m, reqURL)
	}
	v := map[string]any{"set": c.ready(), "mode": c.mode(), "mode_saved": c.Mode, "default_mode": slackDefaultMode(), "public_https": publicHTTPS(),
		"team": c.Team, "team_url": c.TeamURL, "bot_name": c.BotName, "bot_user_id": c.BotUserID,
		"bot_token_set": c.BotToken != "", "signing_secret_set": c.SigningSecret != "", "app_token_set": c.AppToken != "",
		"request_url": reqURL, "manifest": man[c.mode()], "manifests": man, "create_urls": create,
		"socket": slackSocketStatus(), "channel": s.AdvisorySlackChannel}
	if at := slackLastSigned.Load(); at != 0 {
		v["last_request_at"] = time.Unix(at, 0).UTC().Format(time.RFC3339)
	}
	return v
}

// slackHealth is Slack's line in GET /api/me's integrations health.
func slackHealth() map[string]any {
	c := getSettings().Slack
	if c.BotToken == "" && c.AppToken == "" && c.SigningSecret == "" {
		return map[string]any{"state": "off"}
	}
	out := map[string]any{"mode": c.mode(), "team": c.Team}
	switch {
	case !c.ready():
		out["state"] = "incomplete"
	case c.mode() == slackSocket:
		st := slackSocketStatus()
		out["state"], out["error"] = st.State, st.Error
	default:
		out["state"] = "ready" // HTTP: Slack calls prism; nothing to be connected
	}
	return out
}

// slackBotName is the Slack app's name in the manifest prism offers: people mention it as @prism in Slack.
const slackBotName = "prism"

// slackCommand is the slash command the manifest adds: "/prism review <PR link>".
const slackCommand = "/prism"

// slackScopes are the bot scopes prism asks for, and why:
//   - app_mentions:read: hear "@prism review <PR link>" (the app_mention event).
//   - chat:write: answer in the thread, and post notifications (security advisories) to the channel an admin picks.
//   - reactions:write: the 👀 on a mention prism is working on.
//   - commands: the /prism slash command.
//   - channels:read, groups:read: list the public and private channels prism was invited to, for the notification
//     channel picker (users.conversations). Names only: prism reads no messages it isn't mentioned in.
var slackScopes = []string{"app_mentions:read", "channels:read", "chat:write", "commands", "groups:read", "reactions:write"}

// slackEvents are the bot events prism subscribes to.
var slackEvents = []string{"app_mention"}

// slackManifest is the app prism asks Slack to create, for a mode: Socket Mode has no request URLs (Slack sends over
// prism's connection), HTTP sends events and the slash command to requestURL.
func slackManifest(mode, requestURL string) map[string]any {
	cmd := map[string]any{"command": slackCommand, "description": "Review a pull request", "usage_hint": "review <PR link> [quick|standard]", "should_escape": false}
	events := map[string]any{"bot_events": slackEvents}
	if mode == slackHTTP {
		cmd["url"] = requestURL
		events["request_url"] = requestURL
	}
	return map[string]any{
		"display_information": map[string]any{"name": slackBotName, "description": "AI code review. Mention me with a pull request link.", "background_color": "#9f1239"},
		"features": map[string]any{
			"bot_user":       map[string]any{"display_name": slackBotName, "always_online": true},
			"slash_commands": []any{cmd},
		},
		"oauth_config": map[string]any{"scopes": map[string]any{"bot": slackScopes}},
		"settings": map[string]any{
			"event_subscriptions":    events,
			"org_deploy_enabled":     false,
			"socket_mode_enabled":    mode == slackSocket,
			"token_rotation_enabled": false,
		},
	}
}

// slackManifestText is the manifest as an admin copies it (Slack takes JSON or YAML).
func slackManifestText(mode, requestURL string) string {
	b, _ := json.MarshalIndent(slackManifest(mode, requestURL), "", "  ")
	return string(b)
}

// slackCreateURL opens Slack's "create an app from a manifest" with prism's manifest filled in: the admin picks a
// workspace and confirms (docs.slack.dev, "Configuring apps with app manifests": ?new_app=1&manifest_json=<url-encoded
// JSON>). Compact JSON keeps the link short.
func slackCreateURL(mode, requestURL string) string {
	b, _ := json.Marshal(slackManifest(mode, requestURL))
	return "https://api.slack.com/apps?new_app=1&manifest_json=" + url.QueryEscape(string(b))
}

// slackHTTPRequest is slackAPI's request: form-encoded for a url.Values body, JSON otherwise.
func slackHTTPRequest(token, method string, body any) (*http.Request, error) {
	var req *http.Request
	var err error
	if f, ok := body.(url.Values); ok {
		req, err = http.NewRequest("POST", "https://slack.com/api/"+method, strings.NewReader(f.Encode()))
		if err == nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
	} else {
		b, _ := json.Marshal(body)
		req, err = http.NewRequest("POST", "https://slack.com/api/"+method, bytes.NewReader(b))
		if err == nil {
			req.Header.Set("Content-Type", "application/json; charset=utf-8")
		}
	}
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return req, nil
}

// slackAPI calls a Slack Web API method with the bot token: a url.Values body goes form-encoded (the methods that
// read only form arguments, like users.conversations), anything else as JSON. A variable so tests never reach Slack.
var slackAPI = func(token, method string, body, out any) error {
	req, err := slackHTTPRequest(token, method, body)
	if err != nil {
		return err
	}
	res, err := httpc.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(res.Body)
	var r struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if json.Unmarshal(data, &r) != nil || !r.OK {
		return fmt.Errorf("slack %s: %s", method, orDash(r.Error))
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

func slackSay(channel, thread, text string) {
	s := getSettings().Slack
	if s.BotToken == "" {
		return
	}
	if err := slackAPI(s.BotToken, "chat.postMessage", map[string]any{"channel": channel, "thread_ts": thread, "text": text,
		"unfurl_links": false, "unfurl_media": false}, nil); err != nil {
		log.Printf("slack reply: %v", err)
	}
}

// validSlackSignature: v0=HMAC-SHA256(secret, "v0:<ts>:<body>"), and the timestamp within 5 minutes (no replays).
func validSlackSignature(secret string, body []byte, ts, sig string, now time.Time) bool {
	t, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || secret == "" || now.Sub(time.Unix(t, 0)).Abs() > 5*time.Minute {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(mac, "v0:%s:%s", ts, body)
	return hmac.Equal([]byte(sig), []byte("v0="+hex.EncodeToString(mac.Sum(nil))))
}

// slackEsc escapes text for Slack mrkdwn: &, < and > (which also defuses <!channel> and <@U…> mentions).
func slackEsc(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

var (
	slackLink    = regexp.MustCompile(`<(https?://[^>|]+)(?:\|[^>]*)?>`)
	prInText     = regexp.MustCompile(`github\.com/([\w.-]+)/([\w.-]+)/pull/(\d+)|\b([\w.-]+)/([\w.-]+)#(\d+)\b`)
	slackUser    = regexp.MustCompile(`<@[A-Z0-9]+>`)
	slackBareURL = regexp.MustCompile(`https?://\S+`)
)

// slackRequest reads a mention: the PR refs (at most 3) and an optional depth. Slack wraps links as <url|label>.
func slackRequest(text string) (refs [][3]string, depth string) {
	raw := text
	text = slackLink.ReplaceAllString(text, " $1 ")
	text = slackUser.ReplaceAllString(text, " ")
	seen := map[string]bool{}
	for _, m := range prInText.FindAllStringSubmatch(text, -1) {
		o, n, num := m[1], m[2], m[3]
		if o == "" {
			o, n, num = m[4], m[5], m[6]
		}
		k := strings.ToLower(o + "/" + n + "#" + num)
		if !seen[k] && len(refs) < 3 && safeSegment(o) && safeSegment(n) {
			seen[k] = true
			refs = append(refs, [3]string{o, n, num})
		}
	}
	// a depth word inside a link or its label ("deep-learning", "Make the deep scan faster") is not a depth
	rest := prInText.ReplaceAllString(slackBareURL.ReplaceAllString(slackLink.ReplaceAllString(raw, " "), " "), " ")
	depth = depthIn(rest)
	return
}

// depthIn finds a depth word in free text: a whole word, maybe in brackets or quotes, maybe *bold*, _italic_ or
// **both** with balanced markers. deep_link, quick-start and _quick (unbalanced) are not depths.
func depthIn(text string) string {
	for _, w := range strings.Fields(text) {
		w = strings.Trim(w, `([{"'“”‘’,.;:!?)]}`)
		core := strings.TrimLeft(w, "*_")
		lead := w[:len(w)-len(core)]
		core = strings.TrimRight(core, "*_")
		trail := w[len(lead)+len(core):]
		if !balanced(lead, trail) {
			continue
		}
		switch d := strings.ToLower(core); d {
		case "quick", "standard", "deep":
			return d
		}
	}
	return ""
}

// balanced: the closing markers mirror the opening ones (*_x_* , **x**).
func balanced(lead, trail string) bool {
	if len(lead) != len(trail) {
		return false
	}
	for i := range lead {
		if lead[i] != trail[len(trail)-1-i] {
			return false
		}
	}
	return true
}

const slackHelp = "Mention me with a pull request link, for example `@" + slackBotName + " review https://github.com/prism/api/pull/42`. Add `quick` or `standard` to choose the depth."

// slackLastSigned is when a correctly signed request from Slack last reached /hooks/slack (unix seconds): the HTTP
// mode's live check.
var slackLastSigned atomic.Int64

// slackHook is the HTTP mode: Slack's events and slash commands, signed with the app's signing secret.
func slackHook(w http.ResponseWriter, r *http.Request) {
	cfg := getSettings().Slack
	if cfg.SigningSecret == "" {
		hookReply(w, 404, "Slack is not set up in prism")
		return
	}
	if r.Header.Get("X-Slack-Signature") == "" || r.Header.Get("X-Slack-Request-Timestamp") == "" { // unsigned: not worth reading
		hookReply(w, 401, "bad signature")
		return
	}
	body, code, msg := readHookBody(w, r, 1<<20)
	if code != 0 {
		hookReply(w, code, msg)
		return
	}
	serveSlackSigned(w, r, cfg, body)
}

// serveSlackSigned answers a request whose body is read: the signature first (with cfg's signing secret), then
// Slack's URL check, a slash command or an event. A correctly signed request is noted as Slack reaching prism.
func serveSlackSigned(w http.ResponseWriter, r *http.Request, cfg SlackCfg, body []byte) {
	if !validSlackSignature(cfg.SigningSecret, body, r.Header.Get("X-Slack-Request-Timestamp"), r.Header.Get("X-Slack-Signature"), time.Now()) {
		hookReply(w, 401, "bad signature")
		return
	}
	slackLastSigned.Store(time.Now().Unix())
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") { // a slash command
		f, err := url.ParseQuery(string(body))
		if err != nil {
			hookReply(w, 400, "bad form")
			return
		}
		if cfg.BotToken == "" {
			writeJSON(w, 200, map[string]string{"response_type": "ephemeral", "text": "prism isn't connected to Slack yet: an admin finishes it in Settings > Integrations > Slack."})
			return
		}
		writeJSON(w, 200, slackSlash(slashCmd{Command: f.Get("command"), Text: f.Get("text"), User: f.Get("user_id"), Channel: f.Get("channel_id"), Team: f.Get("team_id")}))
		return
	}
	var ev struct {
		Type      string `json:"type"`
		Challenge string `json:"challenge"`
	}
	if json.Unmarshal(body, &ev) != nil {
		hookReply(w, 400, "bad JSON")
		return
	}
	if ev.Type == "url_verification" { // Slack checks the request URL when it is saved in the app's settings
		writeJSON(w, 200, map[string]string{"challenge": ev.Challenge})
		return
	}
	w.WriteHeader(200) // Slack wants an answer within 3 seconds; the work happens after
	if cfg.BotToken != "" {
		slackEventsAPI(body)
	}
}

// slackEventsAPI handles an Events API callback, from /hooks/slack or a Socket Mode envelope: an app_mention starts
// its reviews in the background. A retried event (same event_id) is handled once.
func slackEventsAPI(body []byte) {
	var ev struct {
		Type    string `json:"type"`
		EventID string `json:"event_id"`
		TeamID  string `json:"team_id"`
		Event   struct {
			Type     string `json:"type"`
			User     string `json:"user"`
			UserTeam string `json:"user_team"`
			Team     string `json:"team"`
			BotID    string `json:"bot_id"`
			Text     string `json:"text"`
			Channel  string `json:"channel"`
			TS       string `json:"ts"`
			ThreadTS string `json:"thread_ts"`
		} `json:"event"`
	}
	if json.Unmarshal(body, &ev) != nil {
		return
	}
	if ev.Type != "event_callback" || ev.Event.Type != "app_mention" || ev.Event.BotID != "" || !firstTime("slack:"+ev.EventID) {
		return
	}
	if slackForeignTeam(ev.TeamID, ev.Event.UserTeam, ev.Event.Team) { // someone from another workspace: not ours to serve
		log.Printf("slack: ignored a mention from another workspace (%s)", ev.Event.UserTeam+ev.Event.Team)
		return
	}
	e := ev.Event
	thread := e.ThreadTS
	if thread == "" {
		thread = e.TS
	}
	go handleSlackMention(e.User, e.Channel, e.TS, thread, e.Text)
}

// slashCmd is a /prism command, as either transport delivers it.
type slashCmd struct {
	Command, Text, User, Channel, Team string
}

const slackSlashHelp = "Usage: `" + slackCommand + " review <PR link> [quick|standard]`. prism answers in this channel, so invite it first: `/invite @" + slackBotName + "`."

// slackSlash answers a slash command at once (only the person who typed it sees the answer) and starts the reviews
// in the background, which answer in the channel.
func slackSlash(c slashCmd) map[string]any {
	if slackForeignTeam(c.Team) {
		return map[string]any{"response_type": "ephemeral", "text": "prism only answers the Slack workspace it was connected in."}
	}
	refs, _ := slackRequest(c.Text)
	if len(refs) == 0 || c.Channel == "" {
		return map[string]any{"response_type": "ephemeral", "text": slackSlashHelp}
	}
	go handleSlackMention(c.User, c.Channel, "", "", c.Text)
	return map[string]any{"response_type": "ephemeral", "text": fmt.Sprintf("On it: %d pull request%s. prism answers in this channel (if it isn't in it, `/invite @%s` first).", len(refs), map[bool]string{true: "", false: "s"}[len(refs) == 1], slackBotName)}
}

func handleSlackMention(user, channel, ts, thread, text string) {
	refs, depth := slackRequest(text)
	if len(refs) == 0 {
		slackSay(channel, thread, slackHelp)
		return
	}
	if s := getSettings().Slack; s.BotToken != "" && ts != "" {
		slackAPI(s.BotToken, "reactions.add", map[string]string{"channel": channel, "timestamp": ts, "name": "eyes"}, nil)
	}
	for _, ref := range refs {
		owner, name, numS := ref[0], ref[1], ref[2]
		num, _ := strconv.Atoi(numS)
		label := fmt.Sprintf("<https://github.com/%s/%s/pull/%d|%s/%s#%d>", owner, name, num, owner, name, num)
		c, ok := repoConfig(owner, name)
		if !ok || !c.OnDemand || !c.Slack { // the same answer for a repository prism doesn't list: Slack learns nothing about it
			slackSay(channel, thread, fmt.Sprintf("I can't review %s: reviews from Slack aren't turned on for this repository.", label))
			continue
		}
		rv, err := triggerReview(Trigger{Source: "slack", Event: "mention", By: user, Slack: &SlackReply{Channel: channel, ThreadTS: thread}}, owner, name, num, depth)
		var done alreadyReviewed
		if errors.As(err, &done) { // sameHeadReply's answer, in Slack's link syntax
			where := "review `" + slackEsc(done.rv.ID) + "` in prism"
			if l := reviewLink(done.rv.ID); l != "" {
				where = fmt.Sprintf("<%s|review %s>", l, slackEsc(done.rv.ID))
			}
			slackSay(channel, thread, fmt.Sprintf("I didn't start a review of %s: it was already reviewed at this commit (`%s`), see %s. Push a commit and ask again, or run it again from prism.", label, short(reviewHead(done.rv)), where))
			continue
		}
		if err != nil {
			slackSay(channel, thread, fmt.Sprintf("I didn't start a review of %s: %s", label, slackEsc(notStartedReply(err))))
			continue
		}
		msg := fmt.Sprintf(":eyes: Reviewing %s. I'll post the result here", label)
		if link := reviewLink(rv.ID); link != "" {
			msg += fmt.Sprintf(" (<%s|follow it live>)", link)
		}
		slackSay(channel, thread, msg+".")
	}
}

// slackDone answers the thread a Slack-triggered review came from.
func slackDone(r *Review) {
	r.mu.Lock()
	t := r.Trigger
	r.mu.Unlock()
	if t == nil || t.Slack == nil || superseded(r) {
		return
	}
	msg := renderSlack(r)
	for _, s := range append([]SlackReply{*t.Slack}, t.AlsoSlack...) {
		slackSay(s.Channel, s.ThreadTS, msg)
	}
}

func renderSlack(r *Review) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	pr := fmt.Sprintf("<%s|%s/%s#%d>", r.PR.URL, slackEsc(r.PR.Owner), slackEsc(r.PR.Repo), r.PR.Number)
	var b strings.Builder
	if r.Status == "error" {
		fmt.Fprintf(&b, ":warning: %s: %s", pr, publicError(r.Error, r.Stopped))
	} else {
		risk := map[string]string{"high": ":red_circle: High", "medium": ":large_orange_circle: Medium", "low": ":large_green_circle: Low"}[r.Risk]
		fmt.Fprintf(&b, "*%s* reviewed: risk *%s* · %d verified · %d need a human · %d refuted", pr, orDash(risk), r.Stats.Verified, r.Stats.Uncertain, r.Stats.Refuted)
		if s := strings.TrimSpace(r.Summary); s != "" {
			fmt.Fprintf(&b, "\n>%s", slackEsc(clipRunes(strings.Join(strings.Fields(s), " "), 400)))
		}
		n := 0
		for _, f := range r.Findings {
			if f.Status == "verified" && n < 3 {
				n++
				fmt.Fprintf(&b, "\n• *%s* %s `%s:%s`", strings.ToUpper(f.Severity[:1])+f.Severity[1:], slackEsc(clipRunes(f.Title, 120)), slackEsc(f.Path), lineRange(f))
			}
		}
	}
	var links []string
	if link := reviewLink(r.ID); link != "" {
		links = append(links, fmt.Sprintf("<%s|Open the review in prism>", link))
	}
	if r.Sticky != "" {
		links = append(links, fmt.Sprintf("<%s|Summary on GitHub>", r.Sticky))
	}
	if len(links) > 0 {
		b.WriteString("\n" + strings.Join(links, " · "))
	}
	return b.String()
}
