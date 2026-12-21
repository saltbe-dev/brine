package main

// Apps Brine runs for the person in a container of their own (Vicent), not
// in a session. The daemon mounts the app's binary read-only under appBinDir
// and calls:
//
//	brine-launch app start --name vicent [--restart]   (secrets on stdin)
//	brine-launch app status --name vicent
//	brine-launch app stop --name vicent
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
	"strings"
)

// appSession is the tmux session an app runs in.
const appSession = "app"

// appBinDir is where the daemon mounts the app's binaries (and ffmpeg,
// when it has one). Must match internal/vicent.
const appBinDir = "/opt/vicent/bin"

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

// app is how one app runs.
type app struct {
	argv []string
	// env is fixed: nothing the daemon passes changes where the app listens.
	env []string
}

var apps = map[string]app{
	"vicent": {
		argv: []string{appBinDir + "/vicent", "up"},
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
	secrets, err := readAppSecrets(os.Stdin)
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
	if err := os.MkdirAll("/home/brine/vicent", 0o700); err != nil {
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
func readAppSecrets(r io.Reader) (map[string]string, error) { return readNamed(r, appSecrets) }

// appEnv is the app's environment: the container's own, the app's fixed
// settings, its account, and the embed secret as a 0600 file (never as a
// variable, which `ps e` and the app's children would see).
func appEnv(a app, base []string, secrets map[string]string) ([]string, error) {
	secret := secrets["VICENT_EMBED_SECRET"]
	if len(secret) < 32 {
		return nil, errors.New("no embed secret on stdin")
	}
	if err := os.MkdirAll(appRunDir, 0o700); err != nil {
		return nil, err
	}
	_ = os.Chmod(appRunDir, 0o700)
	file := filepath.Join(appRunDir, "embed-secret")
	// A new file each run: the old secret stops working with the old process.
	_ = os.Remove(file)
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	if _, err := f.WriteString(secret); err != nil {
		f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	var env []string
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "VICENT_") || k == "PATH" || appSecrets[k] {
			continue
		}
		env = append(env, kv)
	}
	path := os.Getenv("PATH")
	if path == "" {
		path = "/usr/local/bin:/usr/bin:/bin"
	}
	// ffmpeg and ffprobe, when Brine has them, are next to the app.
	env = append(env, "PATH="+appBinDir+":"+path)
	env = append(env, a.env...)
	env = append(env, "VICENT_EMBED_SECRET_FILE="+file)
	for k, v := range secrets {
		if k != "VICENT_EMBED_SECRET" {
			env = append(env, k+"="+v)
		}
	}
	return env, nil
}
