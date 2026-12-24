package env

import (
	"context"
	"slices"
	"strings"
	"testing"
	"text/template"

	"github.com/LucasUltremare/brine/internal/execx"
)

func spec() Spec {
	return Spec{
		Name:   "brine-s-0123456789ab",
		Image:  "brine-base:dev",
		Labels: map[string]string{LabelSession: "s-0123456789ab"},
		Mounts: []Mount{
			{Source: "/data/sessions/s-0123456789ab/workspace", Target: Workdir},
			{Source: "/data/sessions/s-0123456789ab/home", Target: HomeDir},
		},
		Env:    map[string]string{"TERM": "xterm-256color"},
		Limits: DefaultLimits,
		Cmd:    []string{"brine-launch", "init"},
	}
}

// Brine as root keeps its projects in /root, which the image closes to the
// container user: Gunter's audits answered "permission denied".
func TestMountsInsideRootHomeCanBeReached(t *testing.T) {
	for _, c := range []struct {
		targets []string
		want    bool
	}{
		{[]string{"/workspace"}, false},
		{[]string{"/rootfs/x"}, false},
		{[]string{"/root/.local/share/brine/repos/me/app"}, true},
		{[]string{"/root", "/root/app"}, false},
	} {
		s := spec()
		s.Mounts = nil
		for _, x := range c.targets {
			s.Mounts = append(s.Mounts, Mount{Source: "/srv/app", Target: x})
		}
		args, err := CreateArgs(s, true, false)
		if err != nil {
			t.Fatal(err)
		}
		got := false
		for i, a := range args {
			if a == "--tmpfs" && strings.HasPrefix(args[i+1], "/root:") {
				got = strings.Contains(args[i+1], "mode=0755")
			}
		}
		if got != c.want {
			t.Errorf("%v: tmpfs over /root = %v", c.targets, got)
		}
	}
}

// Podman copies the image's /root (tens of MB) into the 1 MB tmpfs laid over
// it unless told not to, and the container then fails to start with "No space
// left on device". Docker never copies and would refuse the option.
func TestRootHomeTmpfsNoCopyUp(t *testing.T) {
	for _, podman := range []bool{true, false} {
		s := spec()
		s.Mounts = []Mount{{Source: "/srv/app", Target: "/root/.local/share/brine/repos/me/app"}}
		args, err := CreateArgs(s, podman, false)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for i, a := range args {
			if a == "--tmpfs" && strings.HasPrefix(args[i+1], "/root:") {
				found = true
				if got := strings.Contains(args[i+1], "notmpcopyup"); got != podman {
					t.Errorf("podman=%v: notmpcopyup in %q = %v", podman, args[i+1], got)
				}
			}
		}
		if !found {
			t.Errorf("podman=%v: no tmpfs over /root", podman)
		}
	}
}

// Podman 4.x refuses uid=/gid= on a tmpfs ("unknown mount option"), which broke
// every sign-in container; it takes U instead.
func TestHomeTmpfsOwner(t *testing.T) {
	for _, podman := range []bool{false, true} {
		s := spec()
		s.HomeTmpfs = true
		s.Mounts = nil
		args, err := CreateArgs(s, podman, podman)
		if err != nil {
			t.Fatal(err)
		}
		opt := ""
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "--tmpfs" && strings.HasPrefix(args[i+1], HomeDir+":") {
				opt = args[i+1]
			}
		}
		if opt == "" {
			t.Fatalf("podman=%v: no home --tmpfs in %v", podman, args)
		}
		if !strings.Contains(opt, "mode=0700") {
			t.Errorf("podman=%v: tmpfs %q", podman, opt)
		}
		if podman && (strings.Contains(opt, "uid=") || !strings.Contains(opt, ",U,")) {
			t.Errorf("podman: tmpfs must use U, not uid=/gid=: %q", opt)
		}
		if !podman && !strings.Contains(opt, "uid=1000,gid=1000") {
			t.Errorf("docker: tmpfs must set uid=1000,gid=1000: %q", opt)
		}
	}
}

func TestCreateArgsHardening(t *testing.T) {
	for _, podman := range []bool{false, true} {
		args, err := CreateArgs(spec(), podman, podman)
		if err != nil {
			t.Fatal(err)
		}
		joined := strings.Join(args, " ")
		for _, want := range []string{
			"--cap-drop ALL", "--security-opt no-new-privileges", "--user 1000:1000", "--init",
			"--read-only", "--pids-limit 1024", "--memory 4096m", "--memory-swap 4096m",
			"--label dev.saltbe.brine=1", "--label dev.saltbe.brine.session=s-0123456789ab",
		} {
			if !strings.Contains(joined, want) {
				t.Errorf("podman=%v: missing %q in %s", podman, want, joined)
			}
		}
		for _, bad := range []string{"--privileged", "--cap-add", "--network host", "-v ", "--volume", "docker.sock"} {
			if strings.Contains(joined, bad) {
				t.Errorf("podman=%v: forbidden %q in %s", podman, bad, joined)
			}
		}
		if podman != strings.Contains(joined, "--userns=keep-id:uid=1000,gid=1000") {
			t.Errorf("podman=%v: keep-id mismatch in %s", podman, joined)
		}
		if podman != strings.Contains(joined, "relabel=private") {
			t.Errorf("podman=%v: relabel mismatch", podman)
		}
		// image comes right before the command
		i := slices.Index(args, "brine-base:dev")
		if i < 0 || !slices.Equal(args[i+1:], []string{"brine-launch", "init"}) {
			t.Errorf("image/cmd order wrong: %v", args)
		}
	}
}

func TestValidateRejects(t *testing.T) {
	cases := map[string]func(*Spec){
		"bad name":       func(s *Spec) { s.Name = "my-container" },
		"socket mount":   func(s *Spec) { s.Mounts = append(s.Mounts, Mount{Source: "/var/run/docker.sock", Target: "/s"}) },
		"root mount":     func(s *Spec) { s.Mounts = append(s.Mounts, Mount{Source: "/", Target: "/host"}) },
		"relative mount": func(s *Spec) { s.Mounts = append(s.Mounts, Mount{Source: "data", Target: "/x"}) },
		"comma in path":  func(s *Spec) { s.Mounts[0].Source = "/data/a,b" },
		"token env":      func(s *Spec) { s.Env["CLAUDE_CODE_OAUTH_TOKEN"] = "x" },
		"api key env":    func(s *Spec) { s.Env["OPENAI_API_KEY"] = "x" },
		"path env":       func(s *Spec) { s.Env["PATH"] = "/tmp" },
		"anthropic url":  func(s *Spec) { s.Env["ANTHROPIC_BASE_URL"] = "http://x" },
		"no limits":      func(s *Spec) { s.Limits = Limits{} },
	}
	for name, mut := range cases {
		s := spec()
		mut(&s)
		if _, err := CreateArgs(s, false, false); err == nil {
			t.Errorf("%s: expected rejection", name)
		}
	}
}

// The chosen Claude model reaches the container; 2231c67 sent it but the
// ANTHROPIC_ prefix rule refused every new Claude session.
func TestValidateAllowsModel(t *testing.T) {
	s := spec()
	s.Env["ANTHROPIC_MODEL"] = "opus"
	if err := s.Validate(); err != nil {
		t.Fatalf("ANTHROPIC_MODEL refused: %v", err)
	}
}

type fakeRunner struct {
	calls [][]string
	out   string
}

func (f *fakeRunner) Run(_ context.Context, bin string, args []string, _ execx.Opts) (execx.Result, error) {
	f.calls = append(f.calls, append([]string{bin}, args...))
	return execx.Result{Stdout: []byte(f.out)}, nil
}

func TestListOnlyOwnContainers(t *testing.T) {
	f := &fakeRunner{out: "brine-s-0123456789ab\trunning\ts-0123456789ab\ti-1\nsomeone-else\trunning\t\nbrine-s-ffffffffffff\tExited\ts-ffffffffffff\n"}
	o := NewOCI("docker", false, f, nil)
	cs, err := o.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 2 || cs[1].State != "exited" || cs[0].SessionID != "s-0123456789ab" || cs[0].Instance != "i-1" {
		t.Fatalf("unexpected list: %+v", cs)
	}
	if !slices.Contains(f.calls[0], "label=dev.saltbe.brine=1") {
		t.Fatalf("list must filter by label: %v", f.calls[0])
	}
}

// What Podman hands the `ps --format` template, by major version.
type podman4Row struct{ Labels map[string]string }

type podman6Row struct{ labels map[string]string }

func (r podman6Row) Labels() string           { return "a=b,c=d" }
func (r podman6Row) Label(name string) string { return r.labels[name] }

func TestLabelFormatAcrossPodmanVersions(t *testing.T) {
	labels := map[string]string{LabelSession: "s1"}
	for name, row := range map[string]any{"podman 4": podman4Row{labels}, "podman 6": podman6Row{labels}} {
		for label, want := range map[string]string{LabelSession: "s1", LabelInstance: ""} {
			var b strings.Builder
			tpl, err := template.New("").Parse(labelFormat(label, true))
			if err == nil {
				err = tpl.Execute(&b, row)
			}
			if err != nil || b.String() != want {
				t.Errorf("%s, %s: %q %v", name, label, b.String(), err)
			}
		}
	}
}

func TestActionsRefuseForeignNames(t *testing.T) {
	f := &fakeRunner{}
	o := NewOCI("docker", false, f, nil)
	ctx := context.Background()
	for _, err := range []error{o.Remove(ctx, "postgres"), o.Stop(ctx, "brine-x"), o.Pause(ctx, "")} {
		if err == nil {
			t.Error("expected refusal")
		}
	}
	if _, err := o.Exec(ctx, "postgres", []string{"true"}, ExecOpts{}); err == nil {
		t.Error("exec must refuse foreign names")
	}
	if len(f.calls) != 0 {
		t.Fatalf("runtime must not be called for foreign names: %v", f.calls)
	}
}

func TestAttachCommand(t *testing.T) {
	o := NewOCI("/usr/bin/podman", true, &fakeRunner{}, nil)
	bin, args, _, err := o.AttachCommand("brine-s-0123456789ab")
	if err != nil || bin != "/usr/bin/podman" {
		t.Fatal(err)
	}
	j := strings.Join(args, " ")
	for _, want := range []string{"exec -it", "--detach-keys=", "--user 1000:1000", "attach-session -t main"} {
		if !strings.Contains(j, want) {
			t.Errorf("missing %q in %s", want, j)
		}
	}
	if _, _, _, err := o.AttachCommand("postgres"); err == nil {
		t.Fatal("foreign name accepted")
	}
	// Docker cannot disable detaching: an empty value would mean Ctrl+P,Ctrl+Q.
	d := NewOCI("/usr/bin/docker", false, &fakeRunner{}, nil)
	_, args, _, _ = d.AttachCommand("brine-s-0123456789ab")
	if !slices.Contains(args, "--detach-keys="+DockerDetachKeys) {
		t.Errorf("docker attach keeps the default detach keys: %v", args)
	}
	if slices.Contains(args, "--detach-keys=") {
		t.Error("empty detach keys on docker")
	}
}

func TestParseSize(t *testing.T) {
	cases := map[string]uint64{"581MB": 581e6, "1.5GiB": 1.5 * (1 << 30), "12.3kB": 12300, "0B": 0, "junk": 0, "2GiB ": 2 << 30}
	for in, want := range cases {
		if got := ParseSize(in); got != want {
			t.Errorf("ParseSize(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestHostSocketMount(t *testing.T) {
	join := func(s Spec) string {
		args, err := CreateArgs(s, true, true)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(args, " ")
	}
	s := spec()
	if a := join(s); strings.Contains(a, SocketDir) || strings.Contains(a, "BRINE_RELAY") {
		t.Fatalf("a socket nobody asked for: %s", a)
	}
	s.HostSocket = "/data/run"
	a := join(s)
	if !strings.Contains(a, "--mount type=bind,src=/data/run,dst=/run/brine,readonly --env BRINE_RELAY=1") {
		t.Fatalf("no socket: %s", a)
	}
	if strings.Contains(a, "allow_host_loopback") {
		t.Fatalf("the socket came with the host's loopback: %s", a)
	}
	// It becomes part of --mount: nothing may add options to it.
	for _, bad := range []string{"relative", "/data/run,dst=/etc"} {
		s.HostSocket = bad
		if _, err := CreateArgs(s, true, true); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func TestHostLoopbackOnlyForRootlessPodman(t *testing.T) {
	s := spec()
	s.HostLoopback = true
	const want = "--network slirp4netns:allow_host_loopback=true"
	if a, _ := CreateArgs(s, true, true); !strings.Contains(strings.Join(a, " "), want) {
		t.Fatalf("rootless podman: missing %q in %v", want, a)
	}
	for _, c := range []struct{ podman, rootless bool }{{false, false}, {true, false}} {
		if a, _ := CreateArgs(s, c.podman, c.rootless); strings.Contains(strings.Join(a, " "), "--network") {
			t.Fatalf("%+v: unexpected network option in %v", c, a)
		}
	}
	if a, _ := CreateArgs(spec(), true, true); strings.Contains(strings.Join(a, " "), "--network") {
		t.Fatalf("plain session got a network option: %v", a)
	}
}

func TestRetargetAttach(t *testing.T) {
	o := NewOCI("/usr/bin/podman", true, &fakeRunner{}, nil)
	_, args, _, _ := o.AttachCommand("brine-s-0123456789ab")
	got := RetargetAttach(args, "=sh-2")
	if !strings.HasSuffix(strings.Join(got, " "), "attach-session -t =sh-2") {
		t.Errorf("not retargeted: %v", got)
	}
	if !strings.HasSuffix(strings.Join(args, " "), "attach-session -t main") {
		t.Errorf("the original args changed: %v", args)
	}
	if got := RetargetAttach([]string{"-c", "cat"}, "x"); len(got) != 2 || got[1] != "cat" {
		t.Errorf("args without a target changed: %v", got)
	}
}

// Mounts from the user's own CLI setup are held to SetupItems, read-only, at
// the same path under the home; credential and settings files never mount.
func TestValidateSetupMounts(t *testing.T) {
	ok := []Mount{
		{Source: "/home/u/.claude/CLAUDE.md", Target: HomeDir + "/.claude/CLAUDE.md", ReadOnly: true, Setup: true},
		{Source: "/home/u/.claude/skills", Target: HomeDir + "/.claude/skills", ReadOnly: true, Setup: true},
		{Source: "/home/u/.codex/AGENTS.md", Target: HomeDir + "/.codex/AGENTS.md", ReadOnly: true, Setup: true},
		{Source: "/home/u/.gemini/commands", Target: HomeDir + "/.gemini/commands", ReadOnly: true, Setup: true},
	}
	for _, m := range ok {
		s := spec()
		s.Mounts = append(s.Mounts, m)
		if err := s.Validate(); err != nil {
			t.Errorf("%+v: %v", m, err)
		}
		args, _ := CreateArgs(s, true, true)
		if !slices.Contains(args, "type=bind,src="+m.Source+",dst="+m.Target+",readonly,relabel=private") {
			t.Errorf("not mounted read-only: %v", args)
		}
	}
	bad := []Mount{
		// writable
		{Source: "/home/u/.claude/CLAUDE.md", Target: HomeDir + "/.claude/CLAUDE.md", Setup: true},
		// not on the list
		{Source: "/home/u/.claude", Target: HomeDir + "/.claude", ReadOnly: true, Setup: true},
		{Source: "/home/u/.codex/config.toml", Target: HomeDir + "/.codex/config.toml", ReadOnly: true, Setup: true},
		{Source: "/home/u/.claude/hooks", Target: HomeDir + "/.claude/hooks", ReadOnly: true, Setup: true},
		// another path inside than outside
		{Source: "/home/u/.claude/CLAUDE.md", Target: HomeDir + "/.claude/skills", ReadOnly: true, Setup: true},
		{Source: "/home/u/notes.md", Target: HomeDir + "/.claude/CLAUDE.md", ReadOnly: true, Setup: true},
		{Source: "/home/u/x/../.claude/agents", Target: HomeDir + "/.claude/agents", ReadOnly: true, Setup: true},
		{Source: "/home/u/.claude/agents", Target: "/etc/.claude/agents", ReadOnly: true, Setup: true},
	}
	for _, name := range []string{".credentials.json", ".claude.json", "settings.json", "auth.json", "config.toml", "hosts.yml", "oauth_creds.json"} {
		// Refused even read-only and even when not marked as setup.
		bad = append(bad, Mount{Source: "/home/u/.x/" + name, Target: "/opt/" + name, ReadOnly: true})
	}
	for _, m := range bad {
		s := spec()
		s.Mounts = append(s.Mounts, m)
		if err := s.Validate(); err == nil {
			t.Errorf("accepted %+v", m)
		}
	}
}

func TestFailedSaysWhy(t *testing.T) {
	for stderr, want := range map[string]string{
		"docker: Error response from daemon: bind source path does not exist: /x\n\nRun 'docker run --help' for more information\n": "docker: Error response from daemon: bind source path does not exist: /x",
		"Error response from daemon: No such container: brine-s-1\nfailed to start containers: brine-s-1\n":                         "Error response from daemon: No such container: brine-s-1",
		"Trying to pull x...\nError: no container with name \"brine-s-1\" found: no such container\n":                               "Error: no container with name \"brine-s-1\" found: no such container",
		"": "exit code 125",
	} {
		if got := failed("create container", execx.Result{Code: 125, Stderr: []byte(stderr)}).Error(); got != "create container: "+want {
			t.Errorf("%q: got %q", stderr, got)
		}
	}
}
