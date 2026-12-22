// prism: a local, Claude Code powered pull request reviewer.
//
//	prism                 # open the app
//	prism <PR link>       # open the app and start reviewing that PR
//	prism eval [flags]    # replay saved reviews offline and score them (see prism eval -h)
package main

import (
	"cmp"
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"runtime"
	"time"
)

var model = "opus"

// version is set at build time by scripts/release.sh (-X main.version=...).
var version = "dev"

// licensee is set at build time for a company's own package (scripts/release.sh with PRISM_LICENSEE: -X
// main.licensee=...): the organization the build is licensed to. Empty: the public build (license.go).
var licensee = ""

func main() {
	// PRISM_SECRET_KEY: kept in memory, out of the environment before anything starts a process (secrets.go)
	holdSecretKeyEnv()
	if len(os.Args) > 1 && os.Args[1] == "eval" { // before the server flags: eval has its own
		os.Exit(evalMain(os.Args[2:], os.Stdout, os.Stderr))
	}
	port := flag.Int("port", 4517, "port to listen on")
	host := flag.String("host", "127.0.0.1", "address to listen on; use 0.0.0.0 to let teammates sign in with Google")
	flag.StringVar(&providerFlag, "provider", os.Getenv("PRISM_PROVIDER"), "model provider: claudecode (default), anthropic, openai, ollama or litellm (Settings > Model provider wins once saved)")
	flag.StringVar(&modelFlag, "model", os.Getenv("PRISM_MODEL"), "main model of that provider (default: opus for Claude Code, claude-opus-5-5, gpt-6.2-sol; Settings can change it)")
	fastModelFlag = os.Getenv("PRISM_FAST_MODEL")
	noOpen := flag.Bool("no-open", false, "don't open the browser")
	dbURL := flag.String("db", "", "the Postgres database, postgres://user:password@host:5432/name (remembered for next time; PRISM_DATABASE_URL wins)")
	showVersion := flag.Bool("version", false, "print the version and exit")
	printToken := flag.Bool("print-token", os.Getenv("PRISM_PRINT_TOKEN") != "", "print the admin token link at start even when it would be hidden (Google sign-in and an admin set up, output not a terminal)")
	noTokenLink := flag.Bool("no-token-link", os.Getenv("PRISM_NO_TOKEN_LINK") != "", "turn the admin token link off while Google sign-in and an admin account exist: everyone signs in with Google")
	flag.Parse()
	if *showVersion {
		if l := buildLicensee(); l != "" {
			fmt.Printf("prism %s, licensed to %s\n", version, l)
			return
		}
		fmt.Println("prism", version)
		return
	}

	if providerFlag != "" && !validProvider(providerFlag) {
		log.Fatalf("unknown provider %q: use claudecode, anthropic, openai, ollama or litellm", providerFlag)
	}
	if startupProvider() == provClaudeCode && modelFlag != "" {
		model = modelFlag
	}
	bins := []string{"git"}
	if startupProvider() == provClaudeCode {
		bins = append(bins, "claude")
	}
	for _, bin := range bins {
		if _, err := exec.LookPath(bin); err != nil {
			log.Printf("warning: %s not found on PATH", bin)
		}
	}
	ensureDataDir()
	u := cmp.Or(*dbURL, databaseURL())
	token := randomString(16)
	a := newApp(token)
	if u != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		if err := openDB(ctx, u); err != nil {
			log.Fatalf("can't use the database: %v", err)
		}
		cancel()
		if *dbURL != "" && os.Getenv("PRISM_DATABASE_URL") == "" {
			if err := saveDatabaseURL(*dbURL); err != nil {
				log.Printf("couldn't remember the database address: %v", err)
			}
		}
		if err := a.start(); err != nil { // settings, the Claude token and API keys, interrupted reviews, the background loops
			log.Fatal(err)
		}
		if *noTokenLink {
			if ssoEnabled() && hasAdmin() {
				token = "" // never matches (tokenMatches); set before Serve, so no request saw the old routes
				a.token, a.full = "", routes("")
			} else {
				log.Printf("-no-token-link ignored: it needs Google sign-in and an admin account, or nobody could get in")
			}
		}
	}

	ln, err := net.Listen("tcp", net.JoinHostPort(*host, fmt.Sprint(*port)))
	if err != nil {
		log.Fatalf("listen: %v (is prism already running? try -port)", err)
	}
	listenURL = fmt.Sprintf("http://127.0.0.1:%d", *port)
	if *host != "127.0.0.1" && *host != "localhost" && !ssoEnabled() {
		log.Printf("warning: listening on %s without Google sign-in: only the token link below gets in", *host)
	}
	link := "/?t=" + token
	shown := link
	switch {
	case token == "":
		link, shown = "/", "/ (token link off: sign in with Google)"
	case !*printToken && u != "" && ssoEnabled() && hasAdmin() && !isTerminal(os.Stdout):
		// a server's stdout is a log (journald, CloudWatch, docker logs) that more people read than are prism admins
		shown = " (admin token link not printed: Google sign-in is on and this isn't a terminal; restart with -print-token to print it)"
	}
	url := listenURL + link
	if ref := flag.Arg(0); ref != "" {
		if u == "" {
			log.Printf("review not started: prism has no database yet (connect one in the app, then start the review there)")
		} else if r, err := startRun(reviewOpts{URL: ref}); err != nil { // the same checks as the app: listed, indexed, open
			log.Printf("review not started: %v (start it from the app)", err)
		} else {
			url += "#/reviews/" + r.ID
			if shown == link {
				shown += "#/reviews/" + r.ID
			}
		}
	}
	where := dbWhereText()
	if u == "" {
		// no database: the app opens on onboarding, which connects one; terminal users can still pass -db
		fmt.Fprintf(os.Stderr, noDatabaseHelp, tilde(databaseFile()))
		where = "no database yet"
	}
	fmt.Printf("prism %s running at %s%s\n   data: %s · model: %s · %s · Ctrl+C to stop\n", version, listenURL, shown, where, providerLabel(activeProvider()), cmpOr(mainModel(), "no model chosen"))
	if !*noOpen {
		openBrowser(url)
	}
	log.Fatal(newServer(a).Serve(ln))
}

// isTerminal: f is a terminal (a person is watching), not a pipe, file or log collector.
func isTerminal(f *os.File) bool {
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

func openBrowser(url string) {
	switch runtime.GOOS {
	case "darwin":
		exec.Command("open", url).Start()
	case "windows":
		exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
	default:
		exec.Command("xdg-open", url).Start()
	}
}
