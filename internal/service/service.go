package service

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	systemdUnitPath = "/etc/systemd/system/callsign.service"
	launchdPlist    = "/Library/LaunchDaemons/dev.callsign.daemon.plist"
	winTaskName     = "Callsign"
)

// Spec defines the parameters used to install Callsign as a background OS service.
type Spec struct {
	BinaryPath string
	ConfigPath string
	WorkDir    string
	Domain     string
	User       string
}

// RenderSystemdUnit produces a hardened systemd unit file for Linux hosts.
func RenderSystemdUnit(spec Spec) string {
	args := []string{spec.BinaryPath, "serve"}
	if spec.Domain != "" {
		args = append(args, "--domain", spec.Domain)
	}
	if spec.ConfigPath != "" {
		args = append(args, "--config", spec.ConfigPath)
	}
	userLine := ""
	if spec.User != "" && spec.User != "root" {
		userLine = fmt.Sprintf("User=%s\n", spec.User)
	}
	return fmt.Sprintf(`[Unit]
Description=Callsign Local Domain & Reverse Proxy Daemon
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
%sWorkingDirectory=%s
ExecStart=%s
AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
Restart=always
RestartSec=3

[Install]
WantedBy=multi-user.target
`, userLine, spec.WorkDir, strings.Join(args, " "))
}

// RenderLaunchdPlist produces a macOS LaunchDaemon plist.
func RenderLaunchdPlist(spec Spec) string {
	var argLines []string
	argLines = append(argLines, fmt.Sprintf("\t\t<string>%s</string>", spec.BinaryPath))
	argLines = append(argLines, "\t\t<string>serve</string>")
	if spec.Domain != "" {
		argLines = append(argLines, "\t\t<string>--domain</string>")
		argLines = append(argLines, fmt.Sprintf("\t\t<string>%s</string>", spec.Domain))
	}
	if spec.ConfigPath != "" {
		argLines = append(argLines, "\t\t<string>--config</string>")
		argLines = append(argLines, fmt.Sprintf("\t\t<string>%s</string>", spec.ConfigPath))
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>dev.callsign.daemon</string>
	<key>ProgramArguments</key>
	<array>
%s
	</array>
	<key>WorkingDirectory</key>
	<string>%s</string>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
	<key>StandardOutPath</key>
	<string>/var/log/callsign.log</string>
	<key>StandardErrorPath</key>
	<string>/var/log/callsign.err.log</string>
</dict>
</plist>
`, strings.Join(argLines, "\n"), spec.WorkDir)
}

// RenderWindowsTaskCommand builds the schtasks.exe command line used on Windows.
// Using Task Scheduler (ONSTART / SYSTEM / HIGHEST) avoids Windows SCM Error 1053
// while running Callsign automatically on boot with port 80/443/53 privileges.
func RenderWindowsTaskCommand(spec Spec) string {
	tr := fmt.Sprintf(`\"%s\" serve`, spec.BinaryPath)
	if spec.Domain != "" {
		tr += fmt.Sprintf(" --domain %s", spec.Domain)
	}
	if spec.ConfigPath != "" {
		tr += fmt.Sprintf(` --config \"%s\"`, spec.ConfigPath)
	}
	return fmt.Sprintf(`schtasks /Create /TN %s /TR "%s" /SC ONSTART /RU SYSTEM /RL HIGHEST /F`, winTaskName, tr)
}

// RenderForOS renders the native service configuration for the current operating system.
func RenderForOS(spec Spec) (path string, content string, err error) {
	switch runtime.GOOS {
	case "linux":
		return systemdUnitPath, RenderSystemdUnit(spec), nil
	case "darwin":
		return launchdPlist, RenderLaunchdPlist(spec), nil
	case "windows":
		return "Task Scheduler\\" + winTaskName, RenderWindowsTaskCommand(spec) + "\n", nil
	default:
		return "", "", fmt.Errorf("unsupported operating system %q for service install", runtime.GOOS)
	}
}

// Install registers and starts Callsign as a background system service.
func Install(spec Spec) error {
	if spec.BinaryPath == "" {
		exe, err := os.Executable()
		if err != nil {
			return fmt.Errorf("resolve executable path: %w", err)
		}
		spec.BinaryPath = exe
	}
	if spec.ConfigPath != "" {
		if abs, err := filepath.Abs(spec.ConfigPath); err == nil {
			spec.ConfigPath = abs
		}
	}
	if spec.WorkDir == "" {
		if spec.ConfigPath != "" {
			spec.WorkDir = filepath.Dir(spec.ConfigPath)
		} else if wd, err := os.Getwd(); err == nil {
			spec.WorkDir = wd
		}
	}

	switch runtime.GOOS {
	case "linux":
		unit := RenderSystemdUnit(spec)
		if err := os.WriteFile(systemdUnitPath, []byte(unit), 0o644); err != nil {
			return fmt.Errorf("write %s (re-run with sudo): %w", systemdUnitPath, err)
		}
		if setcapPath, err := exec.LookPath("setcap"); err == nil {
			_ = exec.Command(setcapPath, "cap_net_bind_service=+ep", spec.BinaryPath).Run()
		}
		if out, err := exec.Command("systemctl", "daemon-reload").CombinedOutput(); err != nil {
			return fmt.Errorf("systemctl daemon-reload: %v (%s)", err, strings.TrimSpace(string(out)))
		}
		if out, err := exec.Command("systemctl", "enable", "--now", "callsign").CombinedOutput(); err != nil {
			return fmt.Errorf("systemctl enable --now callsign: %v (%s)", err, strings.TrimSpace(string(out)))
		}
		return nil

	case "darwin":
		plist := RenderLaunchdPlist(spec)
		if err := os.WriteFile(launchdPlist, []byte(plist), 0o644); err != nil {
			return fmt.Errorf("write %s (re-run with sudo): %w", launchdPlist, err)
		}
		_ = exec.Command("launchctl", "bootout", "system", launchdPlist).Run()
		if out, err := exec.Command("launchctl", "bootstrap", "system", launchdPlist).CombinedOutput(); err != nil {
			if out2, err2 := exec.Command("launchctl", "load", "-w", launchdPlist).CombinedOutput(); err2 != nil {
				return fmt.Errorf("launchctl load failed: %v (%s / %s)", err2, strings.TrimSpace(string(out)), strings.TrimSpace(string(out2)))
			}
		}
		return nil

	case "windows":
		taskRun := fmt.Sprintf(`"%s" serve`, spec.BinaryPath)
		if spec.Domain != "" {
			taskRun += fmt.Sprintf(" --domain %s", spec.Domain)
		}
		if spec.ConfigPath != "" {
			taskRun += fmt.Sprintf(` --config "%s"`, spec.ConfigPath)
		}
		_ = exec.Command("schtasks", "/End", "/TN", winTaskName).Run()
		if out, err := exec.Command(
			"schtasks", "/Create",
			"/TN", winTaskName,
			"/TR", taskRun,
			"/SC", "ONSTART",
			"/RU", "SYSTEM",
			"/RL", "HIGHEST",
			"/F",
		).CombinedOutput(); err != nil {
			return fmt.Errorf("schtasks /Create failed (run in Administrator PowerShell): %v (%s)", err, strings.TrimSpace(string(out)))
		}
		if out, err := exec.Command("schtasks", "/Run", "/TN", winTaskName).CombinedOutput(); err != nil {
			return fmt.Errorf("schtasks /Run failed: %v (%s)", err, strings.TrimSpace(string(out)))
		}
		return nil

	default:
		return fmt.Errorf("service install is not supported on %s", runtime.GOOS)
	}
}

// Uninstall stops and removes the Callsign background service.
func Uninstall() error {
	switch runtime.GOOS {
	case "linux":
		_ = exec.Command("systemctl", "disable", "--now", "callsign").Run()
		if err := os.Remove(systemdUnitPath); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove %s (re-run with sudo): %w", systemdUnitPath, err)
		}
		_ = exec.Command("systemctl", "daemon-reload").Run()
		return nil

	case "darwin":
		_ = exec.Command("launchctl", "bootout", "system", launchdPlist).Run()
		_ = exec.Command("launchctl", "unload", "-w", launchdPlist).Run()
		if err := os.Remove(launchdPlist); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove %s (re-run with sudo): %w", launchdPlist, err)
		}
		return nil

	case "windows":
		_ = exec.Command("schtasks", "/End", "/TN", winTaskName).Run()
		if out, err := exec.Command("schtasks", "/Delete", "/TN", winTaskName, "/F").CombinedOutput(); err != nil {
			return fmt.Errorf("schtasks /Delete failed (run in Administrator PowerShell): %v (%s)", err, strings.TrimSpace(string(out)))
		}
		return nil

	default:
		return fmt.Errorf("service uninstall is not supported on %s", runtime.GOOS)
	}
}

// Status returns a human-readable status summary for the OS background service.
func Status() (string, error) {
	switch runtime.GOOS {
	case "linux":
		out, err := exec.Command("systemctl", "is-active", "callsign").CombinedOutput()
		state := strings.TrimSpace(string(out))
		if state == "" && err != nil {
			return "not installed", nil
		}
		return state, nil

	case "darwin":
		out, err := exec.Command("launchctl", "print", "system/dev.callsign.daemon").CombinedOutput()
		if err != nil {
			return "not running / not installed", nil
		}
		if strings.Contains(string(out), "state = running") {
			return "running", nil
		}
		return "loaded", nil

	case "windows":
		out, err := exec.Command("schtasks", "/Query", "/TN", winTaskName, "/FO", "LIST").CombinedOutput()
		if err != nil {
			return "not installed", nil
		}
		if strings.Contains(strings.ToLower(string(out)), "running") {
			return "running", nil
		}
		return "installed (ready)", nil

	default:
		return "", fmt.Errorf("service status is not supported on %s", runtime.GOOS)
	}
}
