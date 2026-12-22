package main

// Secrets at rest: every secret prism keeps in the database (the GitHub App's private key and secrets, the Slack
// tokens, Google's client secret, the Claude token and the providers' API keys) is stored encrypted with AES-256-GCM,
// as "enc:v2:<base64 of nonce||ciphertext>", with the secret's name (its settings field, or its config key) as the
// additional data: a ciphertext copied into another field doesn't decrypt. "enc:v1:" (no additional data, the first
// format) is still read, and written again as v2 on the next save. Encryption happens at the storage boundary only
// (putConfig, getConfig, loadSettings): in memory, and everywhere else in the code, a secret is the plain string.
//
// The key never lives in the database (a key stored next to the ciphertexts it opens would protect nothing against a
// leaked database or backup): PRISM_SECRET_KEY (base64 of 32 bytes), else <data>/secret.key (the same format, 0600),
// created on first run. PRISM_SECRET_KEY is read once and removed from prism's environment, so no
// process prism starts (a claude run, git) inherits it. Losing the key means entering the secrets again; a value that
// can't be decrypted (another key) reads as empty, prism keeps running and admins see a warning. Its stored
// ciphertext is kept, so setting the right key back and restarting brings it back, unless an admin removes that
// integration meanwhile (forgetUnreadableSetting).
//
// Hashed values (trigger tokens, session ids) need no encryption and are not here.

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	encPrefix     = "enc:v2:" // what seal writes: bound to the secret's name
	encPrefixV1   = "enc:v1:" // the first format, read only
	secretKeyEnv  = "PRISM_SECRET_KEY"
	secretKeyFile = "secret.key"
)

// keyState is the key in use and where it came from; err when there is none (then nothing can be sealed or opened).
// transient: the key file couldn't be read or written (an I/O error), so the next use tries again.
type keyState struct {
	aead      cipher.AEAD
	src       string // "PRISM_SECRET_KEY" or the key file's path
	err       error
	transient bool
}

var secretKey struct {
	sync.Mutex
	k        *keyState
	env      string // PRISM_SECRET_KEY as prism started with it
	envTaken bool   // read, and removed from the environment
}

// takeKeyEnv reads PRISM_SECRET_KEY once and removes it from prism's environment: the key stays in memory only.
// Called with secretKey locked.
func takeKeyEnv() string {
	if !secretKey.envTaken {
		secretKey.env, secretKey.envTaken = strings.TrimSpace(os.Getenv(secretKeyEnv)), true
		os.Unsetenv(secretKeyEnv)
	}
	return secretKey.env
}

// holdSecretKeyEnv takes PRISM_SECRET_KEY out of prism's environment at the start of main, before anything starts a
// process; the key itself is loaded from memory when first needed.
func holdSecretKeyEnv() {
	secretKey.Lock()
	takeKeyEnv()
	secretKey.Unlock()
}

// loadSecretKey is the key from env (PRISM_SECRET_KEY's value), else from the key file in dir (created when missing).
// It never returns a nil state.
func loadSecretKey(env, dir string) *keyState {
	if env != "" {
		k, err := parseKey(env)
		if err != nil {
			return &keyState{src: secretKeyEnv, err: fmt.Errorf("%s %w", secretKeyEnv, err)}
		}
		return newKeyState(k, secretKeyEnv)
	}
	return loadKeyFile(dir)
}

func parseKey(s string) ([]byte, error) {
	k, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil || len(k) != 32 {
		return nil, errors.New("must be 32 random bytes in base64 (openssl rand -base64 32)")
	}
	return k, nil
}

// keyFileTries reads of a key file that doesn't parse, keyFileWait apart, before prism takes it for a leftover (an
// older prism wrote the file in place, and a crash or a full disk could leave it empty or cut short) and replaces it.
const keyFileTries = 20

var keyFileWait = 100 * time.Millisecond // tests shorten it

// loadKeyFile reads the key file in dir, creating it when missing. A file that stays empty or malformed can never have
// encrypted anything (it doesn't parse as a key), so it is replaced rather than leaving prism unable to save a secret
// for good; a malformed one is kept aside first (secret.key.bad-<time>), in case it was a key typed by hand.
func loadKeyFile(dir string) *keyState {
	p := filepath.Join(dir, secretKeyFile)
	ioErr := func(what string, err error) *keyState {
		return &keyState{src: p, err: fmt.Errorf("%s %s: %w", what, p, err), transient: true}
	}
	replaced := false
	for try := 0; try < 3*keyFileTries; try++ {
		b, err := os.ReadFile(p)
		if errors.Is(err, fs.ErrNotExist) {
			if err := createKeyFile(dir, p); err != nil && !errors.Is(err, fs.ErrExist) {
				return ioErr("creating", err)
			}
			continue // read what is there now: this prism's key, or the one another prism linked first
		}
		if err != nil {
			return ioErr("reading", err)
		}
		k, perr := parseKey(string(b))
		if perr == nil {
			return newKeyState(k, p)
		}
		if replaced { // replaced, and still not a key: someone else is writing it
			return &keyState{src: p, err: fmt.Errorf("%s %w", p, perr)}
		}
		if try < keyFileTries {
			time.Sleep(keyFileWait)
			continue
		}
		if err := replaceKeyFile(dir, p); err != nil {
			return ioErr("replacing", err)
		}
		replaced = true
	}
	return &keyState{src: p, err: fmt.Errorf("%s keeps changing", p), transient: true}
}

// createKeyFile writes a new random key to a temporary file, syncs it and links it into place: the key file never
// exists half-written, and when two prisms start at once the second link fails (fs.ErrExist) and both read the
// first one's key.
func createKeyFile(dir, p string) error {
	if err := os.MkdirAll(dir, privDir); err != nil {
		return err
	}
	tmp, err := writeKeyTemp(dir)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	if err := os.Link(tmp, p); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return err
		}
		// a file system without hard links: create it in place, O_EXCL so two prisms never write two keys (a reader
		// that finds it half-written waits, see loadKeyFile)
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, privFile)
		if err != nil {
			return err
		}
		return writeKey(f)
	}
	syncDir(dir)
	return nil
}

// replaceKeyFile puts a new key in place of a key file that doesn't parse. Under a lock, so two prisms replacing it
// at once don't replace each other's; one that finds a key there meanwhile keeps it.
func replaceKeyFile(dir, p string) error {
	lock, err := os.OpenFile(p+".lock", os.O_RDWR|os.O_CREATE, privFile)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	b, err := os.ReadFile(p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	case len(bytes.TrimSpace(b)) == 0:
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		log.Printf("secret key: %s was empty (an interrupted first start): creating a new key", tilde(p))
	default:
		if _, perr := parseKey(string(b)); perr == nil {
			return nil // replaced meanwhile
		}
		aside := fmt.Sprintf("%s.bad-%d", p, time.Now().Unix())
		if err := os.Rename(p, aside); err != nil {
			return err
		}
		log.Printf("secret key: %s is not a key (32 bytes in base64): moved it to %s and created a new key", tilde(p), tilde(aside))
	}
	if err := createKeyFile(dir, p); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return nil
}

// writeKeyTemp writes a new random key to a temporary file in dir (0600, synced) and returns its path.
func writeKeyTemp(dir string) (string, error) {
	f, err := os.CreateTemp(dir, ".secret.key-*")
	if err != nil {
		return "", err
	}
	if err := writeKey(f); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// writeKey writes a new random key to f, syncs and closes it.
func writeKey(f *os.File) error {
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		f.Close()
		return err
	}
	_, err := f.WriteString(base64.StdEncoding.EncodeToString(k) + "\n")
	if err == nil {
		err = f.Chmod(privFile)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// syncDir makes a new name in dir durable.
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
}

func newKeyState(k []byte, src string) *keyState {
	b, err := aes.NewCipher(k)
	if err != nil {
		return &keyState{src: src, err: err}
	}
	g, err := cipher.NewGCM(b)
	if err != nil {
		return &keyState{src: src, err: err}
	}
	return &keyState{aead: g, src: src}
}

// currentKey is the key in use, loaded on first use. A key file that couldn't be read or written (an I/O error) is
// tried again on the next use; a key, or a malformed PRISM_SECRET_KEY, is kept.
func currentKey() *keyState {
	secretKey.Lock()
	defer secretKey.Unlock()
	if secretKey.k != nil {
		return secretKey.k
	}
	k := loadSecretKey(takeKeyEnv(), dataDir())
	if !k.transient {
		secretKey.k = k
	}
	return k
}

// initSecretKey loads the key at start and says where it comes from (never the key).
func initSecretKey() {
	k := currentKey()
	if k.err != nil {
		log.Printf("secret key: %v; stored secrets can't be read or saved until it is fixed", k.err)
		return
	}
	log.Printf("secret key: from %s (stored secrets are encrypted with it: back it up)", tilde(k.src))
}

// keySource is where the key comes from, for admins.
func keySource() string {
	k := currentKey()
	if k.src == secretKeyEnv {
		return secretKeyEnv
	}
	return tilde(k.src)
}

// seal encrypts the secret called name (a settings field like "slack.bot_token", or a config key); "" stays "".
func seal(name, plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	k := currentKey()
	if k.err != nil {
		return "", fmt.Errorf("prism's secret key is unavailable, so the %s can't be saved: %w", secretLabel(name), k.err)
	}
	nonce := make([]byte, k.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return encPrefix + base64.StdEncoding.EncodeToString(k.aead.Seal(nonce, nonce, []byte(plain), []byte(name))), nil
}

// isSealed: the stored value is encrypted (any version).
func isSealed(stored string) bool { return strings.HasPrefix(stored, "enc:v") }

// unseal decrypts the stored secret called name. A value without the prefix is taken as it is (stored before prism
// encrypted secrets, by hand, or by a development build): it is encrypted at the next start (upgradeStoredSecrets).
func unseal(name, stored string) (string, error) {
	var aad []byte
	switch {
	case strings.HasPrefix(stored, encPrefix):
		aad = []byte(name)
	case strings.HasPrefix(stored, encPrefixV1):
	case isSealed(stored):
		return "", errors.New("it was encrypted by a newer prism")
	default:
		return stored, nil
	}
	k := currentKey()
	if k.err != nil {
		return "", k.err
	}
	b, err := base64.StdEncoding.DecodeString(stored[len(encPrefix):]) // both prefixes are 7 bytes
	if err != nil || len(b) < k.aead.NonceSize() {
		return "", errors.New("malformed encrypted value")
	}
	n := k.aead.NonceSize()
	p, err := k.aead.Open(nil, b[:n], b[n:], aad)
	if err != nil {
		return "", errors.New("it was encrypted with another key (or for another secret)")
	}
	return string(p), nil
}

// ---- which values are secret ----

// namedSecret is one secret field of the settings: its JSON path (also what the audit log and the warning name, and
// the additional data it is sealed with).
type namedSecret struct {
	name string
	v    *string
}

// secretFields lists every secret in Settings. A new secret field must be added here, or it is stored in plain text.
func (s *Settings) secretFields() []namedSecret {
	return []namedSecret{
		{"google.client_secret", &s.Google.ClientSecret},
		{"github_app.client_secret", &s.GitHubApp.ClientSecret},
		{"github_app.pem", &s.GitHubApp.PEM},
		{"github_app.webhook_secret", &s.GitHubApp.WebhookSecret},
		{"slack.bot_token", &s.Slack.BotToken},
		{"slack.signing_secret", &s.Slack.SigningSecret},
		{"slack.app_token", &s.Slack.AppToken},
	}
}

var secretLabels = map[string]string{
	"google.client_secret": "Google sign-in client secret", "github_app.client_secret": "GitHub App client secret",
	"github_app.pem": "GitHub App private key", "github_app.webhook_secret": "GitHub App webhook secret",
	"slack.bot_token": "Slack bot token", "slack.signing_secret": "Slack signing secret", "slack.app_token": "Slack app token",
	"claude_token": "Claude token",
}

// secretConfigKey: config documents that are one secret string (the Claude token, the providers' API keys).
func secretConfigKey(key string) bool {
	return key == "claude_token" || strings.HasSuffix(key, "_api_key")
}

func secretLabel(name string) string {
	if l, ok := secretLabels[name]; ok {
		return l
	}
	if p, ok := strings.CutSuffix(name, "_api_key"); ok {
		return strings.TrimSuffix(providerLabel(p), " API") + " API key"
	}
	return name
}

// ---- what is known about the stored secrets ----

// stored: the settings' secrets that couldn't be decrypted (with their stored ciphertext, kept on save so the right
// key brings them back), the secret config keys that couldn't, and the settings' secrets stored in plain text (with
// their value: kept as they are when there is no key to encrypt them with).
var stored struct {
	sync.Mutex
	unreadable map[string]string // settings field -> stored ciphertext
	config     map[string]bool   // config key
	plain      map[string]string // settings field -> its plain stored value
	upgrade    bool              // a settings secret is stored in plain text or as enc:v1: (upgradeStoredSecrets)
}

func noteUnreadable(name string, err error) {
	log.Printf("stored secret %s can't be decrypted: %v", name, err)
}

// secretWarning is what admins see when stored secrets can't be decrypted; "" when all could.
func secretWarning() string {
	stored.Lock()
	var names []string
	for n := range stored.unreadable {
		names = append(names, secretLabel(n))
	}
	for n := range stored.config {
		names = append(names, secretLabel(n))
	}
	stored.Unlock()
	if len(names) == 0 {
		return ""
	}
	slices.Sort(names)
	return fmt.Sprintf("stored secrets can't be decrypted: prism's secret key changed (%s or %s). Affected: %s. Restore the original key and restart prism, or enter these again.",
		secretKeyEnv, filepath.Join(tilde(dataDir()), secretKeyFile), strings.Join(names, ", "))
}

// forgetUnreadableSetting: this save removes these secrets on purpose (Slack disconnected, the GitHub App forgotten,
// Google sign-in turned off), so one that couldn't be decrypted loses its stored ciphertext too, instead of coming
// back with the right key. names are field names or prefixes ("slack."). Call it on the copy being saved, inside
// updateSettings' function: it takes effect once that save is stored.
func (s *Settings) forgetUnreadableSetting(names ...string) {
	s.forget = append(s.forget, names...)
}

// sealSettings is the copy of s that is stored (its secrets encrypted) and what to note once it is (commit, nil-safe
// to skip when the write fails). A secret that couldn't be decrypted at load and is still empty keeps its stored
// ciphertext, unless the save forgets it. Without a usable key, a secret stored in plain text that is unchanged is
// stored as it is: only setting a secret needs the key. Nothing known about the stored secrets changes before the
// write succeeds, so a failed seal or write loses no ciphertext.
func sealSettings(s Settings) (Settings, func(), error) {
	forget := s.forget
	s.forget = nil
	stored.Lock()
	defer stored.Unlock()
	var drop []string            // unreadable ciphertexts this save replaces or removes
	plain := map[string]string{} // plain values stored as they are
	for _, f := range s.secretFields() {
		old, unreadable := stored.unreadable[f.name]
		if *f.v == "" {
			if !unreadable {
				continue
			}
			if slices.ContainsFunc(forget, func(p string) bool { return strings.HasPrefix(f.name, p) }) {
				drop = append(drop, f.name)
			} else {
				*f.v = old
			}
			continue
		}
		v, err := seal(f.name, *f.v)
		if err != nil {
			if p, ok := stored.plain[f.name]; ok && p == *f.v { // unchanged since it was read: no key needed
				plain[f.name] = p
				continue
			}
			return Settings{}, nil, err
		}
		if unreadable {
			drop = append(drop, f.name) // set again: the old value is gone for good
		}
		*f.v = v
	}
	return s, func() {
		stored.Lock()
		defer stored.Unlock()
		for _, n := range drop {
			delete(stored.unreadable, n)
		}
		stored.plain, stored.upgrade = plain, len(plain) > 0
	}, nil
}

// openSettings decrypts the secrets of settings just read; one that can't be decrypted reads as empty.
func openSettings(s *Settings) {
	bad, plain, upgrade := map[string]string{}, map[string]string{}, false
	for _, f := range s.secretFields() {
		raw := *f.v
		v, err := unseal(f.name, raw)
		switch {
		case err != nil:
			noteUnreadable(f.name, err)
			bad[f.name] = raw
			v = ""
		case raw != "" && !isSealed(raw):
			plain[f.name], upgrade = raw, true
		case strings.HasPrefix(raw, encPrefixV1):
			upgrade = true
		}
		*f.v = v
	}
	stored.Lock()
	stored.unreadable, stored.plain, stored.upgrade = bad, plain, upgrade
	stored.Unlock()
}

// sealConfig is what putConfig stores for key, and what to note once it is stored (commit, may be nil): the settings
// with their secrets encrypted, a secret string encrypted, anything else as it is.
func sealConfig(key string, v any) (any, func(), error) {
	switch x := v.(type) {
	case Settings:
		return sealSettings(x)
	case *Settings:
		return sealSettings(*x)
	case string:
		if secretConfigKey(key) {
			sealed, err := seal(key, x)
			if err != nil {
				return nil, nil, err
			}
			return sealed, func() { forgetUnreadableConfig(key) }, nil
		}
	}
	return v, nil, nil
}

// openConfig decrypts what getConfig decoded into v, for a secret config key; false when it can't be.
func openConfig(key string, v any) bool {
	p, ok := v.(*string)
	if !ok || !secretConfigKey(key) {
		return true
	}
	plain, err := unseal(key, *p)
	stored.Lock()
	defer stored.Unlock()
	if err != nil {
		noteUnreadable(key, err)
		if stored.config == nil {
			stored.config = map[string]bool{}
		}
		stored.config[key] = true
		*p = ""
		return false
	}
	delete(stored.config, key)
	*p = plain
	return true
}

// forgetUnreadableConfig: the secret was stored again, or deleted.
func forgetUnreadableConfig(key string) {
	stored.Lock()
	delete(stored.config, key)
	stored.Unlock()
}

// upgradeStoredSecrets encrypts, at start, the secrets stored in plain text (saved before prism encrypted them) or as
// enc:v1: (not bound to their names), instead of waiting for someone to enter them again. Only with a usable key; a
// secret that can't be decrypted is left as it is.
func upgradeStoredSecrets() {
	if currentKey().err != nil {
		return
	}
	stored.Lock()
	upgrade := stored.upgrade
	stored.Unlock()
	if upgrade {
		if err := updateSettings(func(*Settings) {}); err != nil { // every secret is sealed again on save
			log.Printf("encrypting the stored settings' secrets: %v", err)
		} else {
			log.Printf("encrypted the stored settings' secrets with the current format")
		}
	}
	raws := map[string]string{} // the secret config keys not stored as enc:v2: yet
	if err := dbRows(`SELECT key, value FROM config WHERE key = 'claude_token' OR key LIKE '%\_api\_key'`, nil, func(r pgx.Rows) error {
		var k string
		var b []byte
		if err := r.Scan(&k, &b); err != nil {
			return err
		}
		var raw string
		if secretConfigKey(k) && json.Unmarshal(b, &raw) == nil && raw != "" && !strings.HasPrefix(raw, encPrefix) {
			raws[k] = raw
		}
		return nil
	}); err != nil {
		log.Printf("listing the stored secrets: %v", err)
		return
	}
	for _, key := range slices.Sorted(maps.Keys(raws)) {
		plain, err := unseal(key, raws[key])
		if err != nil || plain == "" {
			continue
		}
		if err := putConfig(key, plain); err != nil {
			log.Printf("encrypting the stored %s: %v", secretLabel(key), err)
			continue
		}
		log.Printf("encrypted the stored %s with the current format", secretLabel(key))
	}
}
