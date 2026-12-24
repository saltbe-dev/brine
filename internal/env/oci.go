package env

import (
	"context"
	"fmt"
	"os"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/LucasUltremare/brine/internal/execx"
)

// OCI drives a Docker-compatible CLI: `podman` or `docker` (which also covers
// Colima and OrbStack). Every call uses a fixed argument vector.
type OCI struct {
	bin      string
	podman   bool
	rootless bool
	run      execx.Runner
	env      []string
}

// NewOCI returns a backend for bin. podman selects the Podman dialect.
func NewOCI(bin string, podman bool, runner execx.Runner, environ []string) *OCI {
	if runner == nil {
		runner = execx.OS{}
	}
	return &OCI{bin: bin, podman: podman, run: runner, env: environ}
}

// Name is "podman" or "docker".
func (o *OCI) Name() string {
	if o.podman {
		return "podman"
	}
	return "docker"
}

func (o *OCI) call(ctx context.Context, timeout time.Duration, args ...string) (execx.Result, error) {
	return o.run.Run(ctx, o.bin, args, execx.Opts{Timeout: timeout, Env: o.env})
}

// reason picks the line that says why the runtime failed. Docker writes it
// first and ends with a line that does not help ("Run 'docker run --help' for
// more information"); Podman's is the last one.
func reason(stderr []byte) string {
	for _, l := range strings.Split(string(stderr), "\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(strings.TrimPrefix(l, "docker: "), "Error response from daemon: ") {
			return execx.LastLine([]byte(l))
		}
	}
	return execx.LastLine(stderr)
}

func failed(what string, r execx.Result) error {
	msg := reason(r.Stderr)
	if msg == "" {
		msg = execx.LastLine(r.Stdout)
	}
	if r.TimedOut {
		msg = "timed out"
	}
	if msg == "" {
		msg = "exit code " + strconv.Itoa(r.Code)
	}
	return fmt.Errorf("%s: %s", what, msg)
}

// Detect checks the runtime responds and learns whether it is rootless.
func (o *OCI) Detect(ctx context.Context) (Info, error) {
	info := Info{Backend: o.Name(), Flavor: o.Name()}
	verFmt := "{{.Server.Version}}"
	if o.podman {
		verFmt = "{{.Client.Version}}"
	}
	r, err := o.call(ctx, 15*time.Second, "version", "--format", verFmt)
	if err != nil {
		return info, err
	}
	if r.Code != 0 {
		return info, failed(o.Name()+" is not responding", r)
	}
	info.Version = strings.TrimSpace(string(r.Stdout))

	if o.podman {
		r, err = o.call(ctx, 15*time.Second, "info", "--format", "{{.Host.Security.Rootless}}")
		if err == nil && r.Code == 0 {
			info.Rootless = strings.TrimSpace(string(r.Stdout)) == "true"
		}
		r, err = o.call(ctx, 15*time.Second, "info", "--format", "{{.Host.ServiceIsRemote}}")
		if err == nil && r.Code == 0 && strings.TrimSpace(string(r.Stdout)) == "true" {
			info.Remote = true
			info.Flavor = "podman-remote"
		}
	} else {
		r, err = o.call(ctx, 15*time.Second, "info", "--format", "{{.OperatingSystem}}|{{.Name}}|{{.SecurityOptions}}")
		if err == nil && r.Code == 0 {
			s := strings.ToLower(string(r.Stdout))
			switch {
			case strings.Contains(s, "orbstack"):
				info.Flavor = "orbstack"
			case strings.Contains(s, "docker desktop"):
				info.Flavor = "docker-desktop"
			case strings.Contains(s, "colima"):
				info.Flavor = "colima"
			}
			info.Rootless = strings.Contains(s, "name=rootless")
		}
	}
	o.rootless = info.Rootless
	return info, nil
}

// CreateArgs builds the `run` argument vector for s. It is pure so the
// hardening rules can be unit tested without a runtime.
func CreateArgs(s Spec, podman, rootless bool) ([]string, error) {
	return runArgs(s, podman, rootless, []string{"run", "-d"})
}

// InteractiveArgs is CreateArgs for a foreground container on a terminal,
// removed when its process exits.
func InteractiveArgs(s Spec, podman, rootless bool) ([]string, error) {
	head := []string{"run", "--rm", "-it", "--detach-keys="}
	if !podman {
		head[3] += DockerDetachKeys
	}
	return runArgs(s, podman, rootless, head)
}

func runArgs(s Spec, podman, rootless bool, head []string) ([]string, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	args := append(head,
		"--name", s.Name,
		"--hostname", orDefault(s.Hostname, "brine"),
		"--label", LabelKey+"=1",
	)
	keys := make([]string, 0, len(s.Labels))
	for k := range s.Labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		args = append(args, "--label", k+"="+s.Labels[k])
	}
	if podman && rootless {
		// Map the host user to uid 1000 inside, so files in the clone keep
		// the user's ownership on the host.
		args = append(args, "--userns=keep-id:uid=1000,gid=1000")
	}
	args = append(args,
		"--user", ContainerUser,
		"--cap-drop", "ALL",
		"--security-opt", "no-new-privileges",
		"--init",
		"--read-only",
		"--tmpfs", "/tmp:rw,exec,nosuid,nodev,size=1g,mode=1777",
		"--cpus", strconv.FormatFloat(s.Limits.CPUs, 'f', -1, 64),
		"--memory", strconv.Itoa(s.Limits.MemoryMB)+"m",
		"--memory-swap", strconv.Itoa(s.Limits.MemoryMB)+"m",
		"--pids-limit", strconv.Itoa(s.Limits.PIDs),
		"--workdir", Workdir,
	)
	if s.HomeTmpfs {
		// Owned by the container user. Podman (4.x) refuses uid=/gid= on a
		// tmpfs; its U option chowns it to --user instead.
		owner := "uid=1000,gid=1000"
		if podman {
			owner = "U"
		}
		args = append(args, "--tmpfs", HomeDir+":rw,nosuid,nodev,size=64m,"+owner+",mode=0700")
	}
	if underRootHome(s.Mounts) {
		// The image's /root is 0700, so the container user could not reach a
		// folder mounted inside it at its own path (Gunter's project roots when
		// Brine runs as root). An empty one that can be crossed goes over it.
		// Podman copies what the image has at a tmpfs's path into it; the
		// image's /root holds far more than 1 MB, so the copy fails with "No
		// space left on device". Only the empty folder is wanted here.
		opts := "rw,noexec,nosuid,nodev,size=1m,mode=0755"
		if podman {
			opts += ",notmpcopyup"
		}
		args = append(args, "--tmpfs", rootHome+":"+opts)
	}
	if s.HostLoopback && podman && rootless {
		args = append(args, "--network", "slirp4netns:allow_host_loopback=true")
	}
	if s.HostGateway && !podman { // podman names the host host.containers.internal itself
		args = append(args, "--add-host", HostGatewayName+":host-gateway")
	}
	for _, m := range s.Mounts {
		opt := "type=bind,src=" + m.Source + ",dst=" + m.Target
		if m.ReadOnly {
			opt += ",readonly"
		}
		if podman {
			opt += ",relabel=private"
		}
		args = append(args, "--mount", opt)
	}
	if s.HostSocket != "" {
		// No relabel: every container with it shares this folder.
		args = append(args, "--mount", "type=bind,src="+s.HostSocket+",dst="+SocketDir+",readonly",
			"--env", "BRINE_RELAY=1")
	}
	envKeys := make([]string, 0, len(s.Env))
	for k := range s.Env {
		envKeys = append(envKeys, k)
	}
	sort.Strings(envKeys)
	for _, k := range envKeys {
		args = append(args, "--env", k+"="+s.Env[k])
	}
	args = append(args, s.Image)
	args = append(args, s.Cmd...)
	return args, nil
}

const rootHome = "/root"

// underRootHome: a mount goes inside /root, and none is /root itself.
func underRootHome(ms []Mount) bool {
	in := false
	for _, m := range ms {
		t := path.Clean(m.Target)
		if t == rootHome {
			return false
		}
		in = in || strings.HasPrefix(t, rootHome+"/")
	}
	return in
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// Create starts a new detached container.
func (o *OCI) Create(ctx context.Context, s Spec) error {
	args, err := CreateArgs(s, o.podman, o.rootless)
	if err != nil {
		return err
	}
	if err := chownMounts(s, o.rootless); err != nil {
		return fmt.Errorf("giving the session's folders to the container user: %w", err)
	}
	r, err := o.call(ctx, 2*time.Minute, args...)
	if err != nil {
		return err
	}
	if r.Code != 0 {
		return failed("create container", r)
	}
	return nil
}

// Exec runs argv inside a container as the unprivileged user.
func (o *OCI) Exec(ctx context.Context, name string, argv []string, eo ExecOpts) (execx.Result, error) {
	if !ValidName(name) {
		return execx.Result{}, fmt.Errorf("invalid container name %q", name)
	}
	args := []string{"exec"}
	if eo.Stdin != nil {
		args = append(args, "-i")
	}
	args = append(args, "--user", ContainerUser, "--workdir", orDefault(eo.Workdir, Workdir), name)
	args = append(args, argv...)
	return o.run.Run(ctx, o.bin, args, execx.Opts{Stdin: eo.Stdin, Timeout: eo.Timeout, Env: o.env, MaxBytes: eo.MaxBytes})
}

func (o *OCI) simple(ctx context.Context, what string, timeout time.Duration, args ...string) error {
	name := args[len(args)-1]
	if !ValidName(name) {
		return fmt.Errorf("invalid container name %q", name)
	}
	r, err := o.call(ctx, timeout, args...)
	if err != nil {
		return err
	}
	if r.Code != 0 {
		return failed(what, r)
	}
	return nil
}

// Pause freezes every process in the container.
func (o *OCI) Pause(ctx context.Context, name string) error {
	return o.simple(ctx, "pause", 30*time.Second, "pause", name)
}

// Unpause resumes a paused container.
func (o *OCI) Unpause(ctx context.Context, name string) error {
	return o.simple(ctx, "unpause", 30*time.Second, "unpause", name)
}

// Stop stops the container (SIGTERM, then SIGKILL after 5 s).
func (o *OCI) Stop(ctx context.Context, name string) error {
	return o.simple(ctx, "stop", time.Minute, "stop", "-t", "5", name)
}

// Start starts a stopped container.
func (o *OCI) Start(ctx context.Context, name string) error {
	return o.simple(ctx, "start", time.Minute, "start", name)
}

// Remove force-removes the container and its anonymous volumes.
func (o *OCI) Remove(ctx context.Context, name string) error {
	return o.simple(ctx, "remove", time.Minute, "rm", "-f", "-v", name)
}

// labelFormat is the `ps --format` template for one label. Podman 4 has only
// .Labels, a map; Podman 6 made .Labels a string and has .Label, like Docker.
// The template picks at run time: the branch not taken is never evaluated.
func labelFormat(name string, podman bool) string {
	label := `{{.Label "` + name + `"}}`
	if !podman {
		return label
	}
	return `{{if eq (printf "%T" .Labels) "string"}}` + label + `{{else}}{{index .Labels "` + name + `"}}{{end}}`
}

// List returns Brine's containers only (label filter, then name check).
func (o *OCI) List(ctx context.Context) ([]Container, error) {
	format := "{{.Names}}\t{{.State}}\t" + labelFormat(LabelSession, o.podman) + "\t" + labelFormat(LabelInstance, o.podman)
	r, err := o.call(ctx, 30*time.Second, "ps", "-a", "--filter", "label="+LabelKey+"=1", "--format", format)
	if err != nil {
		return nil, err
	}
	if r.Code != 0 {
		return nil, failed("list containers", r)
	}
	return parseList(string(r.Stdout)), nil
}

func parseList(out string) []Container {
	var cs []Container
	for _, line := range strings.Split(out, "\n") {
		f := strings.Split(strings.TrimSpace(line), "\t")
		if len(f) < 2 || !ValidName(f[0]) {
			continue
		}
		c := Container{Name: f[0], State: strings.ToLower(f[1])}
		if len(f) > 2 {
			c.SessionID = f[2]
		}
		if len(f) > 3 {
			c.Instance = f[3]
		}
		cs = append(cs, c)
	}
	return cs
}

// Stats returns a one-shot resource snapshot for the named containers.
func (o *OCI) Stats(ctx context.Context, names []string) (map[string]Stats, error) {
	out := map[string]Stats{}
	var valid []string
	for _, n := range names {
		if ValidName(n) {
			valid = append(valid, n)
		}
	}
	if len(valid) == 0 {
		return out, nil
	}
	args := append([]string{"stats", "--no-stream", "--format", "{{.Name}}\t{{.CPUPerc}}\t{{.MemUsage}}"}, valid...)
	r, err := o.call(ctx, 30*time.Second, args...)
	if err != nil {
		return out, err
	}
	if r.Code != 0 {
		return out, failed("stats", r)
	}
	for _, line := range strings.Split(string(r.Stdout), "\n") {
		f := strings.Split(strings.TrimSpace(line), "\t")
		if len(f) < 3 || !ValidName(f[0]) {
			continue
		}
		var st Stats
		st.CPUPercent, _ = strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(f[1]), "%"), 64)
		if used, limit, ok := strings.Cut(f[2], "/"); ok {
			st.MemBytes = ParseSize(used)
			st.MemLimit = ParseSize(limit)
		}
		out[f[0]] = st
	}
	return out, nil
}

// DockerDetachKeys replaces Docker's default Ctrl+P,Ctrl+Q detach sequence.
// Docker cannot turn detaching off (an empty value means the default), and
// it holds back any key that starts the sequence until the next one arrives,
// which made Ctrl+P lag one keystroke. Ctrl+\ (SIGQUIT) is the key a person
// is least likely to press on purpose; three in a row only detach this
// viewer, which then reconnects.
const DockerDetachKeys = `ctrl-\,ctrl-\,ctrl-\`

// AttachCommand runs a tmux client inside the container, with detaching
// disabled (Podman) or moved out of the way (Docker) so Ctrl+P and Ctrl+Q
// reach the CLI.
func (o *OCI) AttachCommand(name string) (string, []string, []string, error) {
	if !ValidName(name) {
		return "", nil, nil, fmt.Errorf("invalid container name %q", name)
	}
	detach := "--detach-keys="
	if !o.podman {
		detach += DockerDetachKeys
	}
	args := []string{"exec", "-it", detach, "--user", ContainerUser, "--env", "TERM=xterm-256color",
		name, "tmux", "-u", "-f", "/etc/brine/tmux.conf", "attach-session", "-t", "main"}
	return o.bin, args, o.env, nil
}

// ExecCommand is the command that runs argv in a running container with
// stdin attached and no terminal (for streaming output, e.g. Brine's chat).
func (o *OCI) ExecCommand(name string, argv []string) (string, []string, []string, error) {
	if !ValidName(name) {
		return "", nil, nil, fmt.Errorf("invalid container name %q", name)
	}
	args := append([]string{"exec", "-i", "--user", ContainerUser, name}, argv...)
	return o.bin, args, o.env, nil
}

// RunCommand starts a foreground container for s on the caller's terminal.
func (o *OCI) RunCommand(s Spec) (string, []string, []string, error) {
	args, err := InteractiveArgs(s, o.podman, o.rootless)
	if err != nil {
		return "", nil, nil, err
	}
	if err := chownMounts(s, o.rootless); err != nil {
		return "", nil, nil, fmt.Errorf("giving the sign-in folder to the container user: %w", err)
	}
	return o.bin, args, o.env, nil
}

// ImagePresent reports whether ref exists locally.
func (o *OCI) ImagePresent(ctx context.Context, ref string) (bool, error) {
	r, err := o.call(ctx, 30*time.Second, "image", "inspect", "--format", "{{.Id}}", ref)
	if err != nil {
		return false, err
	}
	return r.Code == 0, nil
}

// Pull downloads ref from its registry.
func (o *OCI) Pull(ctx context.Context, ref string) error {
	r, err := o.call(ctx, 30*time.Minute, "pull", ref)
	if err != nil {
		return err
	}
	if r.Code != 0 {
		return failed("pull "+ref, r)
	}
	return nil
}

var sizeRe = regexp.MustCompile(`^([\d.]+)\s*([kKMGT]?i?B)?$`)

// ParseSize converts "581MB", "1.16GiB", "12.3kB" to bytes (0 when unknown).
func ParseSize(s string) uint64 {
	m := sizeRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return 0
	}
	n, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0
	}
	mult := map[string]float64{
		"": 1, "B": 1, "kB": 1e3, "KB": 1e3, "MB": 1e6, "GB": 1e9, "TB": 1e12,
		"KiB": 1 << 10, "MiB": 1 << 20, "GiB": 1 << 30, "TiB": 1 << 40,
	}[m[2]]
	if mult == 0 {
		mult = 1
	}
	return uint64(n * mult)
}

// RuntimeEnv is the minimal environment passed to the runtime CLI: what it
// needs to find its socket or context, and nothing else from the daemon.
func RuntimeEnv() []string {
	keep := []string{"HOME", "USER", "LOGNAME", "TMPDIR", "LANG", "PATH",
		"DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_CONFIG", "DOCKER_CERT_PATH", "DOCKER_TLS_VERIFY",
		"XDG_RUNTIME_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "CONTAINER_HOST", "CONTAINERS_CONF",
		"DBUS_SESSION_BUS_ADDRESS"}
	var out []string
	for _, k := range keep {
		if v, ok := os.LookupEnv(k); ok {
			out = append(out, k+"="+v)
		}
	}
	return out
}

// RetargetAttach points the tmux target (-t) of an AttachCommand at another
// tmux session, for the extra shells. Args without a target are returned as is.
func RetargetAttach(args []string, target string) []string {
	out := append([]string(nil), args...)
	for i := 0; i+1 < len(out); i++ {
		if out[i] == "-t" {
			out[i+1] = target
		}
	}
	return out
}
