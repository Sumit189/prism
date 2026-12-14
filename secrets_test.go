package main

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// testSecretKey is a fresh random key, as if from PRISM_SECRET_KEY.
func testSecretKey() *keyState {
	k := make([]byte, 32)
	rand.Read(k)
	return newKeyState(k, secretKeyEnv)
}

// useSecretKey makes k the key in use for this test.
func useSecretKey(t *testing.T, k *keyState) {
	t.Helper()
	was := currentKey()
	setSecretKey(k)
	t.Cleanup(func() { setSecretKey(was) })
}

func TestSealRoundTrip(t *testing.T) {
	const name = "slack.bot_token"
	for _, v := range []string{"x", "xoxb-123-abc", "-----BEGIN RSA PRIVATE KEY-----\nMIIE…\n-----END RSA PRIVATE KEY-----\n", strings.Repeat("é", 3000)} {
		a, err := seal(name, v)
		// a one-letter value can appear in the base64 by chance, so only longer values are checked for leaking
		if err != nil || !strings.HasPrefix(a, encPrefix) || (len(v) >= 8 && strings.Contains(a, v)) {
			t.Fatalf("seal(%.20q) = %.40q, %v", v, a, err)
		}
		b, _ := seal(name, v)
		if a == b {
			t.Fatal("two seals of one value must differ (a random nonce each)")
		}
		if got, err := unseal(name, a); err != nil || got != v {
			t.Fatalf("unseal: %.20q, %v", got, err)
		}
	}
	if s, err := seal(name, ""); s != "" || err != nil {
		t.Fatalf(`seal("") = %q, %v`, s, err)
	}
	if got, err := unseal(name, "plain-from-a-dev-db"); got != "plain-from-a-dev-db" || err != nil {
		t.Fatalf("a plain stored value is read as it is: %q %v", got, err)
	}
	a, _ := seal(name, "secret")
	if _, err := unseal(name, a[:len(a)-4]+"AAAA"); err == nil {
		t.Fatal("a tampered value must not decrypt")
	}
	if _, err := unseal(name, "enc:v9:AAAA"); err == nil {
		t.Fatal("a format from a newer prism is not plain text")
	}
}

// sealV1 is how the first format stored a secret: no additional data.
func sealV1(t *testing.T, plain string) string {
	t.Helper()
	k := currentKey()
	nonce := make([]byte, k.aead.NonceSize())
	rand.Read(nonce)
	return encPrefixV1 + base64.StdEncoding.EncodeToString(k.aead.Seal(nonce, nonce, []byte(plain), nil))
}

// A v2 ciphertext is bound to its secret's name: copied into another field (or config key) it doesn't decrypt. v1
// values, bound to nothing, are still read.
func TestSealBoundToName(t *testing.T) {
	a, err := seal("slack.bot_token", "xoxb-bot-value")
	if err != nil {
		t.Fatal(err)
	}
	for _, other := range []string{"slack.app_token", "github_app.pem", "claude_token", ""} {
		if got, err := unseal(other, a); err == nil {
			t.Fatalf("a ciphertext moved to %q decrypted: %q", other, got)
		}
	}
	if got, err := unseal("slack.bot_token", a); err != nil || got != "xoxb-bot-value" {
		t.Fatalf("in its own field: %q %v", got, err)
	}
	if got, err := unseal("anything", sealV1(t, "old-format")); err != nil || got != "old-format" {
		t.Fatalf("enc:v1: is still read: %q %v", got, err)
	}
}

// The key file is created on first use, 0600, and read back the same; PRISM_SECRET_KEY wins over it.
func TestSecretKeyFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "home")
	k := loadSecretKey("", dir)
	if k.err != nil {
		t.Fatal(k.err)
	}
	p := filepath.Join(dir, secretKeyFile)
	fi, err := os.Stat(p)
	if err != nil || fi.Mode().Perm() != 0o600 || k.src != p {
		t.Fatalf("key file: %v %v src=%s", fi, err, k.src)
	}
	useSecretKey(t, k)
	enc, _ := seal("x", "hello")
	setSecretKey(loadSecretKey("", dir)) // read back, as a restart would
	if got, err := unseal("x", enc); got != "hello" || err != nil {
		t.Fatalf("after reloading the key file: %q %v", got, err)
	}
	if k := loadSecretKey(newKeyText(), dir); k.err != nil || k.src != secretKeyEnv {
		t.Fatalf("PRISM_SECRET_KEY: %+v", k)
	}
	if k := loadSecretKey("too-short", dir); k.err == nil || k.transient {
		t.Fatal("a malformed PRISM_SECRET_KEY must be refused, for good")
	}
	if es, _ := os.ReadDir(dir); len(es) != 1 {
		t.Fatalf("only the key file is left in the folder: %v", es)
	}
}

// newKeyText is a new key as PRISM_SECRET_KEY or the key file holds it.
func newKeyText() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.StdEncoding.EncodeToString(b)
}

// sameKey: two key states encrypt alike.
func sameKey(a, b *keyState) bool {
	nonce := make([]byte, a.aead.NonceSize())
	return bytes.Equal(a.aead.Seal(nil, nonce, []byte("x"), nil), b.aead.Seal(nil, nonce, []byte("x"), nil))
}

// The key file is never half-written: prisms creating it at once all get the one key. An empty or malformed key file
// (an interrupted first start) doesn't leave prism without a key for good: it is replaced, a malformed one kept aside.
func TestSecretKeyFileRecovers(t *testing.T) {
	was := keyFileWait
	keyFileWait = time.Millisecond
	t.Cleanup(func() { keyFileWait = was })

	dir := filepath.Join(t.TempDir(), "home")
	keys := make([]*keyState, 8)
	var wg sync.WaitGroup
	for i := range keys {
		wg.Go(func() { keys[i] = loadKeyFile(dir) })
	}
	wg.Wait()
	for i, k := range keys {
		if k.err != nil || !sameKey(k, keys[0]) {
			t.Fatalf("prism %d started at the same time got another key (or none): %v", i, k.err)
		}
	}
	if es, _ := os.ReadDir(dir); len(es) != 1 || es[0].Name() != secretKeyFile {
		t.Fatalf("no temporary file is left: %v", es)
	}

	p := filepath.Join(dir, secretKeyFile)
	for _, c := range []struct{ name, text string }{{"empty", ""}, {"malformed", "not-a-key\n"}} {
		os.RemoveAll(dir)
		os.MkdirAll(dir, 0o700)
		os.WriteFile(p, []byte(c.text), 0o600)
		k := loadKeyFile(dir)
		if k.err != nil {
			t.Fatalf("%s key file: %v", c.name, k.err)
		}
		b, _ := os.ReadFile(p)
		if _, err := parseKey(string(b)); err != nil {
			t.Fatalf("%s key file: not replaced by a key: %q", c.name, b)
		}
		aside, _ := filepath.Glob(p + ".bad-*")
		if c.text == "" && len(aside) != 0 {
			t.Fatalf("an empty file has nothing to keep: %v", aside)
		}
		if c.text != "" {
			if len(aside) != 1 {
				t.Fatalf("a malformed key file is kept aside: %v", aside)
			}
			if b, _ := os.ReadFile(aside[0]); string(b) != c.text {
				t.Fatalf("kept aside as it was: %q", b)
			}
		}
	}
}

// withKeyLoad runs the test with no key loaded yet, PRISM_SECRET_KEY not read yet, as at start.
func withKeyLoad(t *testing.T) {
	t.Helper()
	secretKey.Lock()
	k, env, taken := secretKey.k, secretKey.env, secretKey.envTaken
	secretKey.k, secretKey.env, secretKey.envTaken = nil, "", false
	secretKey.Unlock()
	t.Cleanup(func() {
		secretKey.Lock()
		secretKey.k, secretKey.env, secretKey.envTaken = k, env, taken
		secretKey.Unlock()
	})
}

// An I/O error reading or creating the key file is not kept: the next use tries again.
func TestSecretKeyIOErrorRetried(t *testing.T) {
	withKeyLoad(t)
	t.Setenv(secretKeyEnv, "")
	file := filepath.Join(t.TempDir(), "a-file")
	os.WriteFile(file, nil, 0o600)
	t.Setenv("PRISM_HOME", filepath.Join(file, "home")) // under a file: can't be created
	if k := currentKey(); k.err == nil || !k.transient {
		t.Fatalf("a data folder that can't be created: %+v", k)
	}
	t.Setenv("PRISM_HOME", filepath.Join(t.TempDir(), "home"))
	if k := currentKey(); k.err != nil {
		t.Fatalf("the error must not stick: %v", k.err)
	}
}

// PRISM_SECRET_KEY is read once and removed from prism's environment, so nothing prism starts inherits it; it is
// never read again (the key stays in memory). A claude run never gets it either way.
func TestSecretKeyEnvRemoved(t *testing.T) {
	t.Setenv(secretKeyEnv, newKeyText())
	for _, e := range claudeEnv() {
		if strings.HasPrefix(e, secretKeyEnv+"=") {
			t.Fatal("a claude run gets PRISM_SECRET_KEY")
		}
	}
	withKeyLoad(t)
	t.Setenv("PRISM_HOME", t.TempDir())
	k := currentKey()
	if k.err != nil || k.src != secretKeyEnv {
		t.Fatalf("the key from PRISM_SECRET_KEY: %+v", k)
	}
	if _, ok := os.LookupEnv(secretKeyEnv); ok {
		t.Fatal("PRISM_SECRET_KEY must be removed from the environment once read")
	}
	enc, _ := seal("x", "hello")
	setSecretKey(nil) // loaded again: from memory, not from the (now empty) environment or a key file
	if k2 := currentKey(); k2.src != secretKeyEnv || !sameKey(k, k2) {
		t.Fatalf("loaded again: %+v", k2)
	}
	if got, err := unseal("x", enc); got != "hello" || err != nil {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(dataDir(), secretKeyFile)); err == nil {
		t.Fatal("no key file is created when PRISM_SECRET_KEY is set")
	}

	// main takes it out of the environment first thing, before the key is needed
	withKeyLoad(t)
	text := newKeyText()
	t.Setenv(secretKeyEnv, text)
	holdSecretKeyEnv()
	if _, ok := os.LookupEnv(secretKeyEnv); ok {
		t.Fatal("holdSecretKeyEnv leaves PRISM_SECRET_KEY in the environment")
	}
	want, _ := parseKey(text)
	if k := currentKey(); k.src != secretKeyEnv || !sameKey(k, newKeyState(want, secretKeyEnv)) {
		t.Fatalf("the key held in memory: %+v", k)
	}
}

// Every secret is "enc:v2:" in the database, in the settings and as its own config row; prism reads them back plain.
func TestSecretsEncryptedInDatabase(t *testing.T) {
	h := authServer(t)
	useTestApp(t, "prism-test")
	tok := map[string]string{"X-Token": "tok"}
	if w := do(t, h, "PUT", "/api/settings", `{"google":{"client_id":"cid","client_secret":"google-secret-value"}}`, tok); w.Code != 200 {
		t.Fatalf("settings: %d %s", w.Code, w.Body)
	}
	if err := updateSettings(func(s *Settings) {
		s.Slack.BotToken, s.Slack.SigningSecret, s.Slack.AppToken = "xoxb-bot-value", "signing-value", "xapp-app-value"
	}); err != nil {
		t.Fatal(err)
	}
	if err := setClaudeToken("sk-ant-oat01-claude-token-value"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { setClaudeToken("") })
	if err := setProviderKey(provOpenAI, "sk-openai-key-value"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { setProviderKey(provOpenAI, "") })

	raw := configText("settings")
	for _, plain := range []string{"google-secret-value", "xoxb-bot-value", "signing-value", "xapp-app-value", "test-key-not-real", testAppSecret} {
		if strings.Contains(raw, plain) {
			t.Errorf("the stored settings hold %q in plain text", plain)
		}
	}
	var s Settings
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		t.Fatal(err)
	}
	for _, f := range s.secretFields() {
		if f.name == "github_app.client_secret" { // the test app has none
			continue
		}
		if !strings.HasPrefix(*f.v, encPrefix) {
			t.Errorf("%s is stored as %.20q, want %s", f.name, *f.v, encPrefix)
		}
	}
	for _, key := range []string{"claude_token", keyConfigName(provOpenAI)} {
		if v := configText(key); !strings.HasPrefix(v, `"`+encPrefix) || strings.Contains(v, "value") {
			t.Errorf("%s is stored as %s", key, v)
		}
	}
	// read back as a restart does
	if err := loadSettings(); err != nil {
		t.Fatal(err)
	}
	got := getSettings()
	if got.Google.ClientSecret != "google-secret-value" || got.Slack.BotToken != "xoxb-bot-value" || got.GitHubApp.PEM != "test-key-not-real" || got.GitHubApp.WebhookSecret != testAppSecret {
		t.Fatalf("decrypted settings: %+v %+v", got.Google, got.Slack)
	}
	var ct string
	if !getConfig("claude_token", &ct) || ct != "sk-ant-oat01-claude-token-value" {
		t.Fatalf("claude token read back: %q", ct)
	}
	// the API still never returns a secret
	w := do(t, h, "GET", "/api/settings", "", tok)
	for _, plain := range []string{"google-secret-value", "xoxb-bot-value", "signing-value", "xapp-app-value", "claude-token-value", "sk-openai", "enc:v"} {
		if strings.Contains(w.Body.String(), plain) {
			t.Errorf("GET /api/settings returns %q", plain)
		}
	}
}

// A plain value stored by hand is read as it is, and encrypted on the next save.
func TestPlainSecretReencrypted(t *testing.T) {
	authServer(t)
	if err := dbExec(`UPDATE config SET value = jsonb_set(value, '{slack}', '{"bot_token":"xoxb-plain"}') WHERE key = 'settings'`); err != nil {
		t.Fatal(err)
	}
	loadSettings()
	if getSettings().Slack.BotToken != "xoxb-plain" {
		t.Fatal("a plain stored secret must be read as it is")
	}
	if err := updateSettings(func(s *Settings) { s.BaseURL = "https://prism.example.com" }); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(configText("settings"), "xoxb-plain") {
		t.Fatal("the next save must encrypt it")
	}
}

// Another key: prism keeps running, the secret reads as empty, admins get the warning, and a save keeps what is
// stored so the right key brings it back.
func TestWrongSecretKey(t *testing.T) {
	h := authServer(t)
	useTestApp(t, "prism-test")
	if err := updateSettings(func(s *Settings) { s.Slack.BotToken = "xoxb-bot-value" }); err != nil {
		t.Fatal(err)
	}
	if err := setProviderKey(provAnthropic, "sk-ant-api-key-value"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { setProviderKey(provAnthropic, "") })
	right := currentKey()
	useSecretKey(t, testSecretKey())
	if err := loadSettings(); err != nil {
		t.Fatalf("settings with secrets of another key must still load: %v", err)
	}
	t.Cleanup(func() { setSecretKey(right); loadSettings() })
	s := getSettings()
	if s.Slack.BotToken != "" || s.GitHubApp.PEM != "" || s.GitHubApp.Slug != "prism-test" {
		t.Fatalf("undecryptable secrets read as empty, the rest as it is: %+v", s.Slack)
	}
	var k string
	if getConfig(keyConfigName(provAnthropic), &k) || k != "" {
		t.Fatalf("an undecryptable key reads as absent: %q", k)
	}
	warn := secretWarning()
	for _, want := range []string{"stored secrets can't be decrypted: prism's secret key changed", secretKeyEnv, secretKeyFile, "Slack bot token", "GitHub App private key", "Anthropic"} {
		if !strings.Contains(warn, want) {
			t.Errorf("warning %q lacks %q", warn, want)
		}
	}
	w := do(t, h, "GET", "/api/me", "", map[string]string{"X-Token": "tok"})
	if !strings.Contains(w.Body.String(), "secret_warning") {
		t.Fatalf("/api/me for an admin carries the warning: %s", w.Body)
	}
	// a save meanwhile (a sign-in stamps the member) keeps the stored ciphertext
	if err := updateSettings(func(s *Settings) { s.BaseURL = "https://x.example.com" }); err != nil {
		t.Fatal(err)
	}
	setSecretKey(right)
	if err := loadSettings(); err != nil {
		t.Fatal(err)
	}
	if s := getSettings(); s.Slack.BotToken != "xoxb-bot-value" || s.GitHubApp.PEM != "test-key-not-real" {
		t.Fatalf("the right key must bring the secrets back: %q", s.Slack.BotToken)
	}
	if getConfig(keyConfigName(provAnthropic), &k); k != "sk-ant-api-key-value" {
		t.Fatalf("provider key with the right key: %q", k)
	}
	if secretWarning() != "" {
		t.Fatalf("no warning once everything decrypts: %s", secretWarning())
	}
}

// brokenKey is a malformed PRISM_SECRET_KEY: nothing can be sealed or opened.
var brokenKey = &keyState{src: secretKeyEnv, err: errors.New("PRISM_SECRET_KEY must be 32 random bytes in base64")}

// failConfigWrites makes every write to the config table fail until the returned function is called.
func failConfigWrites(t *testing.T) func() {
	t.Helper()
	if err := dbExec(`ALTER TABLE config ADD CONSTRAINT test_no_writes CHECK (false) NOT VALID`); err != nil {
		t.Fatal(err)
	}
	undo := func() { dbExec(`ALTER TABLE config DROP CONSTRAINT IF EXISTS test_no_writes`) }
	t.Cleanup(undo)
	return undo
}

// Removing an integration while its secrets can't be decrypted removes them for good: the warning about them goes,
// and the right key doesn't bring the integration back.
func TestDeliberateClearForgetsUnreadable(t *testing.T) {
	h := authServer(t)
	useTestApp(t, "prism-test")
	tok := map[string]string{"X-Token": "tok"}
	if err := updateSettings(func(s *Settings) {
		s.Slack.BotToken, s.Slack.SigningSecret = "xoxb-bot-value", "signing-value"
		s.Google.ClientID, s.Google.ClientSecret = "cid", "google-secret-value"
	}); err != nil {
		t.Fatal(err)
	}
	right := currentKey()
	useSecretKey(t, testSecretKey())
	loadSettings()
	t.Cleanup(func() { setSecretKey(right); loadSettings() })
	for _, want := range []string{"Slack bot token", "Google sign-in client secret", "GitHub App private key"} {
		if !strings.Contains(secretWarning(), want) {
			t.Fatalf("warning lacks %q: %s", want, secretWarning())
		}
	}
	// a save meanwhile keeps them (TestWrongSecretKey); these remove them on purpose
	if w := do(t, h, "DELETE", "/api/integrations/slack", "", tok); w.Code != 200 {
		t.Fatalf("disconnect Slack: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "PUT", "/api/settings", `{"google":{"client_id":"","client_secret":""}}`, tok); w.Code != 200 {
		t.Fatalf("turn Google sign-in off: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "DELETE", "/api/github-app", "", tok); w.Code != 200 {
		t.Fatalf("forget the GitHub App: %d %s", w.Code, w.Body)
	}
	if w := secretWarning(); w != "" {
		t.Fatalf("removed secrets are no longer missing: %s", w)
	}
	setSecretKey(right)
	if err := loadSettings(); err != nil {
		t.Fatal(err)
	}
	s := getSettings()
	if s.Slack.BotToken != "" || s.Slack.SigningSecret != "" || s.Google.ClientSecret != "" || s.GitHubApp.PEM != "" || s.GitHubApp.WebhookSecret != "" {
		t.Fatalf("a removed integration came back with the right key: slack %q google %q app %q", s.Slack.BotToken, s.Google.ClientSecret, s.GitHubApp.PEM)
	}
	if w := secretWarning(); w != "" {
		t.Fatalf("no warning: %s", w)
	}
}

// A save that fails, at the seal (a malformed PRISM_SECRET_KEY) or at the write, loses no stored ciphertext: a later
// save still keeps it, the warning still names it, and the right key still brings it back.
func TestUnreadableKeptWhenSaveFails(t *testing.T) {
	authServer(t)
	if err := updateSettings(func(s *Settings) { s.Slack.BotToken = "xoxb-bot-value" }); err != nil {
		t.Fatal(err)
	}
	if err := setProviderKey(provAnthropic, "sk-ant-api-key-value"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { setProviderKey(provAnthropic, "") })
	right := currentKey()
	t.Cleanup(func() { setSecretKey(right); loadSettings() })
	back := func(step string) {
		t.Helper()
		setSecretKey(right)
		if err := loadSettings(); err != nil {
			t.Fatal(err)
		}
		if s := getSettings(); s.Slack.BotToken != "xoxb-bot-value" {
			t.Fatalf("%s: the right key must still bring the secret back: %q", step, s.Slack.BotToken)
		}
	}

	// the seal fails
	setSecretKey(brokenKey)
	loadSettings()
	if err := updateSettings(func(s *Settings) { s.Slack.BotToken = "xoxb-new-value" }); err == nil {
		t.Fatal("setting a secret without a key must fail")
	}
	if err := updateSettings(func(s *Settings) { s.BaseURL = "https://a.example.com" }); err != nil {
		t.Fatalf("a save that sets no secret doesn't need the key: %v", err)
	}
	if !strings.Contains(secretWarning(), "Slack bot token") {
		t.Fatalf("warning: %s", secretWarning())
	}
	back("failed seal")

	// the write fails
	setSecretKey(testSecretKey())
	loadSettings()
	var k string
	getConfig(keyConfigName(provAnthropic), &k)
	undo := failConfigWrites(t)
	if err := updateSettings(func(s *Settings) { s.Slack.BotToken = "xoxb-new-value" }); err == nil {
		t.Fatal("the write was supposed to fail")
	}
	if err := updateSettings(func(s *Settings) { s.Slack = SlackCfg{}; s.forgetUnreadableSetting("slack.") }); err == nil {
		t.Fatal("the write was supposed to fail")
	}
	if err := setProviderKey(provAnthropic, "sk-ant-api-new-value"); err == nil {
		t.Fatal("the write was supposed to fail")
	}
	for _, want := range []string{"Slack bot token", "Anthropic"} {
		if !strings.Contains(secretWarning(), want) {
			t.Fatalf("a failed write forgot %s: %s", want, secretWarning())
		}
	}
	undo()
	if err := updateSettings(func(s *Settings) { s.BaseURL = "https://b.example.com" }); err != nil {
		t.Fatal(err)
	}
	back("failed write")
}

// Without a usable key, a secret stored in plain text (saved before prism encrypted secrets) is stored as it is by an
// unrelated save; only setting or changing a secret needs the key. With the key back, it is encrypted.
func TestBrokenKeyKeepsPlainSecrets(t *testing.T) {
	authServer(t)
	if err := dbExec(`UPDATE config SET value = jsonb_set(value, '{slack}', '{"bot_token":"xoxb-plain"}') WHERE key = 'settings'`); err != nil {
		t.Fatal(err)
	}
	right := currentKey()
	t.Cleanup(func() { setSecretKey(right); loadSettings() })
	setSecretKey(brokenKey)
	loadSettings()
	if getSettings().Slack.BotToken != "xoxb-plain" {
		t.Fatal("a plain stored secret is read as it is")
	}
	for i := range 2 {
		if err := updateSettings(func(s *Settings) { s.BaseURL = fmt.Sprintf("https://%d.example.com", i) }); err != nil {
			t.Fatalf("an unrelated save must not need the key: %v", err)
		}
		if !strings.Contains(configText("settings"), `"xoxb-plain"`) {
			t.Fatalf("the plain secret is stored as it was read: %s", configText("settings"))
		}
	}
	if err := updateSettings(func(s *Settings) { s.Slack.SigningSecret = "new-signing-secret" }); err == nil {
		t.Fatal("setting a secret needs the key")
	}
	if err := updateSettings(func(s *Settings) { s.Slack.BotToken = "xoxb-changed" }); err == nil {
		t.Fatal("changing a plain secret needs the key")
	}
	setSecretKey(right)
	if err := updateSettings(func(s *Settings) { s.BaseURL = "https://key.example.com" }); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(configText("settings"), "xoxb-plain") {
		t.Fatal("with the key, the next save encrypts it")
	}
}

// At start, secrets stored in plain text or as enc:v1: are encrypted as enc:v2:, in the settings and as config rows,
// and read back the same.
func TestUpgradeStoredSecrets(t *testing.T) {
	authServer(t)
	if err := dbExec(`UPDATE config SET value = jsonb_set(jsonb_set(value, '{slack}', $1::jsonb), '{google}', $2::jsonb) WHERE key = 'settings'`,
		`{"bot_token":"xoxb-plain"}`, fmt.Sprintf(`{"client_id":"cid","client_secret":%q}`, sealV1(t, "google-v1"))); err != nil {
		t.Fatal(err)
	}
	stale := map[string]string{"claude_token": "sk-ant-oat01-plain-token", keyConfigName(provOpenAI): sealV1(t, "sk-openai-v1")}
	for k, v := range stale {
		if err := dbExec(`INSERT INTO config (key, value) VALUES ($1, to_jsonb($2::text))`, k, v); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { deleteConfig(k) })
	}
	if err := loadSettings(); err != nil {
		t.Fatal(err)
	}
	upgradeStoredSecrets()

	raw := configText("settings")
	var s Settings
	json.Unmarshal([]byte(raw), &s)
	if !strings.HasPrefix(s.Slack.BotToken, encPrefix) || !strings.HasPrefix(s.Google.ClientSecret, encPrefix) || strings.Contains(raw, "xoxb-plain") {
		t.Fatalf("settings secrets after the upgrade: %q %q", s.Slack.BotToken, s.Google.ClientSecret)
	}
	for k := range stale {
		if v := configText(k); !strings.HasPrefix(v, `"`+encPrefix) {
			t.Fatalf("%s after the upgrade: %s", k, v)
		}
	}
	loadSettings()
	if got := getSettings(); got.Slack.BotToken != "xoxb-plain" || got.Google.ClientSecret != "google-v1" {
		t.Fatalf("read back: %q %q", got.Slack.BotToken, got.Google.ClientSecret)
	}
	for k, want := range map[string]string{"claude_token": "sk-ant-oat01-plain-token", keyConfigName(provOpenAI): "sk-openai-v1"} {
		var v string
		if !getConfig(k, &v) || v != want {
			t.Fatalf("%s read back: %q", k, v)
		}
	}
	// nothing to do the next time
	before := configText("settings")
	upgradeStoredSecrets()
	if configText("settings") != before {
		t.Fatal("secrets already in the current format are not saved again")
	}
}
