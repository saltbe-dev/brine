package main

// Apps Brine runs for the person in a container of their own (Vicent,
// Gunter), not in a session. The daemon mounts the app's binary read-only
// under the app's binDir and calls:
//
//	brine-launch app start --name NAME [--restart]   (secrets on stdin)
//	brine-launch app status --name NAME
//	brine-launch app stop --name NAME
//
// start prints "started" when it started the app, "running" when it already
// ran (nothing changed, the secrets on stdin were not used).

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// appSession is the tmux session an app runs in.
const appSession = "app"

// appBinDir is where the daemon mounts Vicent's binaries (and ffmpeg, when
// it has one). Must match internal/vicent.
const appBinDir = "/opt/vicent/bin"

// gunterBinDir is where the daemon mounts Gunter's binary. Must match
// internal/gunter.
const gunterBinDir = "/opt/gunter/bin"

// appRunDir holds the app's per-run secret: in /tmp, which is memory, and
// emptied whenever the container stops. The folder is the app's user's own,
// so Vicent deletes the file once it has read it. A variable for the tests.
var appRunDir = "/tmp/brine-app"

// chromePath is the image's Chrome (image/Dockerfile).
const chromePath = "/opt/chrome-headless-shell/chrome"

// appSecrets are what an app may receive on stdin: the CLIs' tokens and
// keys (internal/vicent, clis.go) and the embed secret, which becomes a file.
var appSecrets = map[string]bool{
	"CLAUDE_CODE_OAUTH_TOKEN": true,
	"ANTHROPIC_API_KEY":       true,
	"OPENAI_API_KEY":          true,
	"GEMINI_API_KEY":          true,
	"VICENT_EMBED_SECRET":     true,
}

// gunterSecret are the names Gunter takes on stdin: its two tokens, and the
// tokens of the MCP servers it guards (GUNTER_UP_<NAME>, see
// internal/gunter).
var gunterSecret = regexp.MustCompile(`^(GUNTER_ADMIN_TOKEN|GUNTER_HTTP_TOKEN|GUNTER_UP_[A-Z0-9_]{1,64})$`)

// app is how one app runs.
type app struct {
	argv []string
	// env is fixed: nothing the daemon passes changes where the app listens.
	env []string
	// binDir is put first on PATH.
	binDir string
	// prefix: the app's own variables, never taken from the container.
	prefix string
	// secret says which names the app takes on stdin.
	secret func(name string) bool
	// embed: the app needs the per-run embed secret as a file (Vicent).
	embed bool
	// dataDir is made before the app starts.
	dataDir string
}

var apps = map[string]app{
	"vicent": {
		binDir:  appBinDir,
		prefix:  "VICENT_",
		secret:  func(n string) bool { return appSecrets[n] },
		embed:   true,
		dataDir: "/home/brine/vicent",
		argv:    []string{appBinDir + "/vicent", "up"},
		env: []string{
			"VICENT_EMBEDDED=1",
			"VICENT_DATA_DIR=/home/brine/vicent",
			"VICENT_LISTEN=127.0.0.1:7633",
			"VICENT_PREVIEW_LISTEN=127.0.0.1:7634",
			// The image's headless Chrome, for exports (PDF, PNG,
			// PowerPoint). The wrapper, which finds its libraries; the
			// binary alone fails on libgbm. No sandbox, as for
			// brine-browser-mcp: the container is the sandbox.
			"VICENT_BROWSER=" + chromePath,
			"VICENT_BROWSER_NO_SANDBOX=1",
		},
	},
	// Gunter, the MCP firewall (internal/gunter): it listens on this
	// container's loopback only (bridge.json, written by the daemon in its
	// home), where the daemon dials in.
	"gunter": {
		binDir:  gunterBinDir,
		prefix:  "GUNTER_",
		secret:  gunterSecret.MatchString,
		dataDir: "/home/brine/.gunter",
		argv:    []string{gunterBinDir + "/gunter", "serve"},
		env:     []string{"GUNTER_HOME=/home/brine/.gunter"},
	},
}

func appCmd(args []string) error {
	if len(args) < 1 {
		usage()
	}
	verb := args[0]
	fs := flag.NewFlagSet("app", flag.ContinueOnError)
	name := fs.String("name", "", "the app")
	restart := fs.Bool("restart", false, "stop it first when it runs")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	a, ok := apps[*name]
	if !ok {
		return fmt.Errorf("unknown app %q", *name)
	}
	switch verb {
	case "status":
		if tmux("has-session", "-t", appSession).Run() == nil {
			fmt.Println("running")
		} else {
			fmt.Println("stopped")
		}
		return nil
	case "stop":
		_ = tmux("kill-session", "-t", appSession).Run()
		return nil
	case "start":
	default:
		usage()
	}
	secrets, err := readAppSecrets(os.Stdin, a)
	if err != nil {
		return err
	}
	if tmux("has-session", "-t", appSession).Run() == nil {
		if !*restart {
			fmt.Println("running")
			return nil
		}
		_ = tmux("kill-session", "-t", appSession).Run()
	}
	env, err := appEnv(a, os.Environ(), secrets)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(a.dataDir, 0o700); err != nil {
		return err
	}
	cmd := tmux(append([]string{"new-session", "-d", "-s", appSession, "-x", "160", "-y", "48", "-c", "/home/brine", "--"}, a.argv...)...)
	// Secrets go into the environment of the tmux server, not any argv.
	cmd.Env = env
	cmd.Stdin = nil
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("tmux new-session: %v: %s", err, strings.TrimSpace(string(out)))
	}
	fmt.Println("started")
	return nil
}

// readAppSecrets is readSecrets for an app's names.
func readAppSecrets(r io.Reader, a app) (map[string]string, error) { return readMatching(r, a.secret) }

// appEnv is the app's environment: the container's own, the app's fixed
// settings, its account or tokens, and for Vicent the embed secret as a 0600
// file (never as a variable, which `ps e` and the app's children would see).
func appEnv(a app, base []string, secrets map[string]string) ([]string, error) {
	file := ""
	if a.embed {
		var err error
		if file, err = embedFile(secrets["VICENT_EMBED_SECRET"]); err != nil {
			return nil, err
		}
	}
	var env []string
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, a.prefix) || k == "PATH" || a.secret(k) {
			continue
		}
		env = append(env, kv)
	}
	path := os.Getenv("PATH")
	if path == "" {
		path = "/usr/local/bin:/usr/bin:/bin"
	}
	// ffmpeg and ffprobe, when Brine has them, are next to the app.
	env = append(env, "PATH="+a.binDir+":"+path)
	env = append(env, a.env...)
	if file != "" {
		env = append(env, "VICENT_EMBED_SECRET_FILE="+file)
	}
	keys := make([]string, 0, len(secrets))
	for k := range secrets {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if k != "VICENT_EMBED_SECRET" {
			env = append(env, k+"="+secrets[k])
		}
	}
	return env, nil
}

// embedFile writes Vicent's per-run secret to a new 0600 file in appRunDir.
func embedFile(secret string) (string, error) {
	if len(secret) < 32 {
		return "", errors.New("no embed secret on stdin")
	}
	if err := os.MkdirAll(appRunDir, 0o700); err != nil {
		return "", err
	}
	_ = os.Chmod(appRunDir, 0o700)
	file := filepath.Join(appRunDir, "embed-secret")
	// A new file each run: the old secret stops working with the old process.
	_ = os.Remove(file)
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	if _, err := f.WriteString(secret); err != nil {
		f.Close()
		return "", err
	}
	return file, f.Close()
}
