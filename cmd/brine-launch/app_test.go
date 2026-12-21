package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAppEnv(t *testing.T) {
	// The file lives in the container's /tmp, a tmpfs (internal/env).
	if !strings.HasPrefix(appRunDir, "/tmp/") {
		t.Fatalf("the secret's folder %q is not in /tmp", appRunDir)
	}
	appRunDir = filepath.Join(t.TempDir(), "run")
	secret := strings.Repeat("s", 64)
	base := []string{"HOME=/home/brine", "PATH=/usr/bin", "VICENT_LISTEN=0.0.0.0:80", "VICENT_EMBED_SECRET=leak", "TERM=xterm"}
	env, err := appEnv(apps["vicent"], base, map[string]string{"VICENT_EMBED_SECRET": secret, "CLAUDE_CODE_OAUTH_TOKEN": "tok"})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		got[k] = append(got[k], v)
	}
	want := map[string]string{
		"VICENT_EMBEDDED": "1", "VICENT_LISTEN": "127.0.0.1:7633", "VICENT_PREVIEW_LISTEN": "127.0.0.1:7634",
		"VICENT_DATA_DIR": "/home/brine/vicent", "CLAUDE_CODE_OAUTH_TOKEN": "tok", "HOME": "/home/brine", "TERM": "xterm",
		"VICENT_EMBED_SECRET_FILE": filepath.Join(appRunDir, "embed-secret"),
		"VICENT_BROWSER":           "/opt/chrome-headless-shell/chrome", "VICENT_BROWSER_NO_SANDBOX": "1",
	}
	for k, v := range want {
		if len(got[k]) != 1 || got[k][0] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	if _, ok := got["VICENT_EMBED_SECRET"]; ok {
		t.Fatal("the secret is in the environment")
	}
	if p := got["PATH"]; len(p) != 1 || !strings.HasPrefix(p[0], appBinDir+":") {
		t.Errorf("PATH %q: ffmpeg next to the app comes first", p)
	}
	f := filepath.Join(appRunDir, "embed-secret")
	b, err := os.ReadFile(f)
	if err != nil || string(b) != secret {
		t.Fatalf("secret file: %q %v", b, err)
	}
	for _, p := range []string{f, appRunDir} {
		fi, _ := os.Stat(p)
		if fi.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s is %v", p, fi.Mode())
		}
	}
	// Vicent deletes the file once it has read it (its folder is the
	// user's own); the next run gets a new file all the same.
	if err := os.Remove(f); err != nil {
		t.Fatalf("Vicent cannot delete its secret's file: %v", err)
	}
	if _, err := appEnv(apps["vicent"], base, map[string]string{"VICENT_EMBED_SECRET": strings.Repeat("t", 64)}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(f); string(b) != strings.Repeat("t", 64) {
		t.Fatal("the secret file kept the old run's secret")
	}
	if _, err := appEnv(apps["vicent"], base, map[string]string{}); err == nil {
		t.Fatal("started without a secret")
	}
}

func TestAppSecretsAccepted(t *testing.T) {
	if _, err := readAppSecrets(strings.NewReader("VICENT_EMBED_SECRET=x\nANTHROPIC_API_KEY=y\n")); err != nil {
		t.Fatal(err)
	}
	// Every CLI Vicent works with; nothing else.
	if _, err := readAppSecrets(strings.NewReader("OPENAI_API_KEY=x\nGEMINI_API_KEY=y\nCLAUDE_CODE_OAUTH_TOKEN=z\n")); err != nil {
		t.Fatal(err)
	}
	for _, l := range []string{"GH_TOKEN=x\n", "BRINE_MCP_TOKEN=x\n", "PATH=/tmp\n"} {
		if _, err := readAppSecrets(strings.NewReader(l)); err == nil {
			t.Fatalf("an app took %q", l)
		}
	}
	// The sessions' list is untouched.
	if _, err := readSecrets(strings.NewReader("VICENT_EMBED_SECRET=x\n")); err == nil {
		t.Fatal("a session's CLI took the embed secret")
	}
}
