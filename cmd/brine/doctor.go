package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/LucasUltremare/brine/internal/env"
	"github.com/LucasUltremare/brine/internal/paths"
)

// doctorCmd checks that this computer can run Brine and says how to fix what
// is missing. It only reads; it changes nothing.
func doctorCmd(args []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	image := envOr("BRINE_IMAGE", defaultImage)
	problems := 0
	ok := func(msg string) { fmt.Println("  ✓ " + msg) }
	warn := func(msg, fix string) {
		fmt.Println("  ! " + msg)
		if fix != "" {
			fmt.Println("      " + fix)
		}
	}
	bad := func(msg, fix string) {
		problems++
		fmt.Println("  ✗ " + msg)
		if fix != "" {
			fmt.Println("      " + fix)
		}
	}

	fmt.Println("Brine", version)
	wsl := isWSL()
	if wsl {
		ok("Windows (WSL2): Brine runs in Linux; open it in the Windows browser (`brine` does it)")
	}
	b, info, err := env.Choose(ctx, "")
	if err != nil {
		bad("No container runtime: "+err.Error(),
			"Install Podman (Linux) or Colima / OrbStack / Docker Desktop (macOS), then start it.")
	} else {
		ok(fmt.Sprintf("Container runtime: %s (%s %s)", info.Flavor, info.Backend, info.Version))
		if wsl && info.Flavor == "docker-desktop" {
			warn("Docker Desktop from WSL: sessions work, but the Brine agent's container may not reach Brine's MCP endpoint.",
				"Podman installed inside WSL is recommended (get.sh --install-deps does it).")
		}
		if info.Remote {
			where, fix := "another machine", "Install Podman on this computer and remove the connection: podman system connection rm --all"
			if wsl {
				where = "Podman Desktop's machine on Windows"
				fix = "Install Podman inside this WSL distribution (sudo apt install -y podman uidmap slirp4netns), then remove the connection to Windows: podman system connection rm --all (Podman Desktop keeps its own containers)."
			}
			bad("Podman sends containers to "+where+", which cannot see this computer's folders: sign-ins (GitHub, Codex) and sessions fail.", fix)
		} else if !info.Rootless {
			warn("The runtime is not rootless: a container escape would be root on this machine.",
				"Podman rootless is recommended on Linux. On macOS the runtime runs inside a VM, which limits this.")
			if runtime.GOOS == "linux" && os.Geteuid() != 0 && os.Geteuid() != env.ContainerUID && info.Flavor != "docker-desktop" {
				bad("Sessions run as uid 1000 and this rootful runtime keeps host ownership, so they cannot write folders Brine makes as uid "+strconv.Itoa(os.Geteuid())+".",
					"Use Podman rootless (recommended), or run Brine as root or as uid 1000.")
			}
		}
		if present, err := b.ImagePresent(ctx, image); err != nil || !present {
			fix := "Build it once: " + info.Backend + " build -f image/Dockerfile -t " + image + " . (in the brine source folder)"
			if first, _, ok := strings.Cut(image, "/"); ok && strings.ContainsAny(first, ".:") {
				// A published image (ghcr.io/...): a release install pulls it.
				fix = "Pull it: " + info.Backend + " pull " + image + " (Brine also tries on start; a private package needs " + info.Backend + " login first)"
			}
			bad("Session image "+image+" is missing.", fix)
		} else {
			ok("Session image: " + image)
		}
	}
	if _, err := exec.LookPath("git"); err != nil {
		bad("git is not installed.", "Projects are git repositories; install git.")
	} else {
		ok("git")
	}

	data := paths.DataDir()
	if outsideShared(info.Flavor, runtime.GOOS, data) {
		warn("Data folder "+data+" is outside the folders "+info.Flavor+" shares with its containers (only your home folder by default).",
			"Sessions fail with \"bind source path does not exist\". Use a data folder under your home (BRINE_DATA), or share this folder in the runtime's settings.")
	}
	if st, err := os.Stat(data); err != nil {
		warn("Data folder "+data+" does not exist yet.", "It is made on the first `brine up`.")
	} else if st.Mode().Perm()&0o077 != 0 {
		bad(fmt.Sprintf("Data folder %s is readable by others (%o).", data, st.Mode().Perm()), "chmod 700 "+data)
	} else {
		ok("Data folder: " + data)
	}

	if !daemonRunning() {
		warn("Brine is not running.", "Start it with `brine` (opens the browser) or `brine start`.")
	} else {
		ok("Brine is running")
		var accts []struct {
			ID        string `json:"id"`
			Name      string `json:"name"`
			Connected bool   `json:"connected"`
		}
		var projs []struct {
			Name     string `json:"name"`
			HostPath string `json:"host_path"`
		}
		if wsl || info.Flavor == "colima" {
			if err := newClient().do("GET", "/api/v1/projects", nil, &projs); err == nil {
				for _, p := range projs {
					if outsideShared(info.Flavor, runtime.GOOS, p.HostPath) {
						warn("Project "+p.Name+" ("+p.HostPath+") is outside the folders "+info.Flavor+" shares with its containers.",
							"Sessions of this project fail with \"bind source path does not exist\". Move it under your home folder, or share it in the runtime's settings.")
					}
					if wsl && strings.HasPrefix(p.HostPath, "/mnt/") {
						warn("Project "+p.Name+" lives on the Windows disk ("+p.HostPath+"): sessions there are slow.",
							"Clone it inside WSL instead (for example under ~/code) and add that folder.")
					}
				}
			}
		}
		if err := newClient().do("GET", "/api/v1/accounts", nil, &accts); err == nil {
			var on, off []string
			for _, a := range accts {
				if a.Connected {
					on = append(on, a.Name)
				} else {
					off = append(off, a.Name)
				}
			}
			if len(on) == 0 {
				warn("No AI CLI account connected.", "Settings → Accounts, or `brine accounts`.")
			} else {
				ok("Connected: " + strings.Join(on, ", "))
			}
			if len(off) > 0 {
				fmt.Println("    not connected: " + strings.Join(off, ", "))
			}
		}
	}
	doctorHardware(ctx)
	if problems > 0 {
		return fmt.Errorf("%d problem(s) to fix", problems)
	}
	fmt.Println("Ready.")
	return nil
}

// outsideShared reports whether dir is somewhere the container runtime cannot
// mount, so a session there fails with "bind source path does not exist". Only
// Colima on macOS is that strict: it shares the home folder and nothing else
// (Docker Desktop and OrbStack share /Users, /Volumes, /private and /tmp). It
// is a cheap, best-effort path check and only ever a warning.
func outsideShared(flavor, goos, dir string) bool {
	if goos != "darwin" || flavor != "colima" || dir == "" {
		return false
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return false
	}
	within := func(p string) bool {
		rel, err := filepath.Rel(home, p)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}
	if within(dir) {
		return false
	}
	// A path under home reached through a symlink (or the reverse) is shared by
	// where it really is.
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		if rh, err := filepath.EvalSymlinks(home); err == nil {
			home = rh
		}
		return !within(real)
	}
	return true
}
