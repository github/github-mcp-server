package oauth

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// errNoDisplay reports that the host has no display server, so no browser can be
// launched. It is a definitive headless signal (unlike a generic launch error),
// which lets the flow prefer device authorization — the only channel reachable
// from a browser on another machine (e.g. a remote SSH session).
var errNoDisplay = errors.New("no display server detected")

// openBrowser tries to open url in the user's default browser. It returns an
// error when no browser can plausibly be launched so the caller can fall back
// to elicitation. On Linux it treats a headless session (no display server) as
// unopenable, which is the common case for SSH and containers.
func openBrowser(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "linux":
		if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
			return errNoDisplay
		}
		cmd = exec.Command("xdg-open", url)
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		return fmt.Errorf("unsupported platform: %s", runtime.GOOS)
	}

	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return err
	}
	// The launcher (xdg-open/open/rundll32) exits as soon as it hands off to the
	// browser. Reap it asynchronously so it does not linger as a zombie for the
	// lifetime of this long-running server.
	go func() { _ = cmd.Wait() }()
	return nil
}

// isRunningInDocker reports whether the process is running inside a Docker,
// containerd, or Podman container. Detection relies on Linux-specific paths and
// is always false elsewhere. The result decides whether to skip a random-port
// PKCE flow and whether to bind the callback listener to all interfaces so a
// fixed published port can reach it.
func isRunningInDocker() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	return containerMarkersPresent("/")
}

func containerMarkersPresent(root string) bool {
	if os.Getenv("container") == "podman" {
		return true
	}
	if _, err := os.Stat(filepath.Join(root, ".dockerenv")); err == nil {
		return true
	}
	if _, err := os.Stat(filepath.Join(root, "run", ".containerenv")); err == nil {
		return true
	}
	if data, err := os.ReadFile(filepath.Join(root, "proc", "1", "cgroup")); err == nil {
		s := string(data)
		if strings.Contains(s, "docker") || strings.Contains(s, "containerd") {
			return true
		}
	}
	return false
}
