package service

import (
	"strings"
	"testing"
)

func TestRenderSystemdUnit(t *testing.T) {
	unit := RenderSystemdUnit(Spec{
		BinaryPath: "/usr/local/bin/callsign",
		ConfigPath: "/etc/callsign/callsign.yaml",
		WorkDir:    "/etc/callsign",
		Domain:     "x,home",
		User:       "cofy",
	})

	checks := []string{
		"User=cofy",
		"WorkingDirectory=/etc/callsign",
		"ExecStart=/usr/local/bin/callsign serve --domain x,home --config /etc/callsign/callsign.yaml",
		"AmbientCapabilities=CAP_NET_BIND_SERVICE",
		"Restart=always",
	}
	for _, want := range checks {
		if !strings.Contains(unit, want) {
			t.Errorf("systemd unit missing %q:\n%s", want, unit)
		}
	}
}

func TestRenderLaunchdPlist(t *testing.T) {
	plist := RenderLaunchdPlist(Spec{
		BinaryPath: "/usr/local/bin/callsign",
		ConfigPath: "/Users/cofy/callsign.yaml",
		WorkDir:    "/Users/cofy",
		Domain:     "john",
	})

	checks := []string{
		"<string>dev.callsign.daemon</string>",
		"<string>/usr/local/bin/callsign</string>",
		"<string>--domain</string>",
		"<string>john</string>",
		"<key>RunAtLoad</key>",
		"<key>KeepAlive</key>",
	}
	for _, want := range checks {
		if !strings.Contains(plist, want) {
			t.Errorf("launchd plist missing %q:\n%s", want, plist)
		}
	}
}

func TestRenderWindowsTaskCommand(t *testing.T) {
	cmd := RenderWindowsTaskCommand(Spec{
		BinaryPath: `C:\Program Files\Callsign\callsign.exe`,
		ConfigPath: `C:\Users\cofy\callsign.yaml`,
		Domain:     "x,home",
	})
	checks := []string{
		"schtasks /Create /TN Callsign",
		"/SC ONSTART",
		"/RU SYSTEM",
		"/RL HIGHEST",
		"--domain x,home",
		`callsign.exe`,
	}
	for _, want := range checks {
		if !strings.Contains(cmd, want) {
			t.Errorf("windows task command missing %q:\n%s", want, cmd)
		}
	}
}
