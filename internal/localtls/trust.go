package localtls

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

const (
	linuxDebianCertPath = "/usr/local/share/ca-certificates/callsign-local-ca.crt"
	linuxRHELCertPath   = "/etc/pki/ca-trust/source/anchors/callsign-local-ca.crt"
	linuxArchCertPath   = "/etc/ca-certificates/trust-source/anchors/callsign-local-ca.crt"
)

// Trust installs the local Root CA into the host operating system's system trust store.
func Trust(ca *CA) (string, error) {
	certPath := ca.CertPath()

	switch runtime.GOOS {
	case "darwin":
		out, err := exec.Command(
			"security", "add-trusted-cert",
			"-d", "-r", "trustRoot",
			"-k", "/Library/Keychains/System.keychain",
			certPath,
		).CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("macOS keychain trust failed (re-run with sudo): %v (%s)", err, strings.TrimSpace(string(out)))
		}
		return "macOS System Keychain", nil

	case "linux":
		return trustLinux(ca)

	case "windows":
		out, err := exec.Command("certutil", "-addstore", "-f", "Root", certPath).CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("windows certutil failed (run in Administrator terminal): %v (%s)", err, strings.TrimSpace(string(out)))
		}
		return "Windows Root Certificate Store", nil

	default:
		return "", fmt.Errorf("automatic trust installation is not supported on %s (manually import %s)", runtime.GOOS, certPath)
	}
}

// Untrust removes the local Root CA from the host operating system's trust store.
func Untrust(ca *CA) (string, error) {
	switch runtime.GOOS {
	case "darwin":
		out, err := exec.Command(
			"security", "remove-trusted-cert",
			"-d", ca.CertPath(),
		).CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("macOS keychain untrust failed (re-run with sudo): %v (%s)", err, strings.TrimSpace(string(out)))
		}
		return "macOS System Keychain", nil

	case "linux":
		return untrustLinux()

	case "windows":
		out, err := exec.Command("certutil", "-delstore", "Root", ca.Certificate().Subject.CommonName).CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("windows certutil delete failed (run in Administrator terminal): %v (%s)", err, strings.TrimSpace(string(out)))
		}
		return "Windows Root Certificate Store", nil

	default:
		return "", fmt.Errorf("automatic untrust is not supported on %s", runtime.GOOS)
	}
}

func trustLinux(ca *CA) (string, error) {
	pemBytes := ca.CertPEM()

	if updater, err := exec.LookPath("update-ca-certificates"); err == nil {
		if err := os.WriteFile(linuxDebianCertPath, pemBytes, 0o644); err != nil {
			return "", fmt.Errorf("write %s (re-run with sudo): %w", linuxDebianCertPath, err)
		}
		if out, err := exec.Command(updater).CombinedOutput(); err != nil {
			return "", fmt.Errorf("update-ca-certificates failed: %v (%s)", err, strings.TrimSpace(string(out)))
		}
		return linuxDebianCertPath + " (update-ca-certificates)", nil
	}

	if updater, err := exec.LookPath("update-ca-trust"); err == nil {
		if err := os.WriteFile(linuxRHELCertPath, pemBytes, 0o644); err != nil {
			return "", fmt.Errorf("write %s (re-run with sudo): %w", linuxRHELCertPath, err)
		}
		if out, err := exec.Command(updater, "extract").CombinedOutput(); err != nil {
			return "", fmt.Errorf("update-ca-trust extract failed: %v (%s)", err, strings.TrimSpace(string(out)))
		}
		return linuxRHELCertPath + " (update-ca-trust)", nil
	}

	if updater, err := exec.LookPath("trust"); err == nil {
		if err := os.WriteFile(linuxArchCertPath, pemBytes, 0o644); err != nil {
			return "", fmt.Errorf("write %s (re-run with sudo): %w", linuxArchCertPath, err)
		}
		if out, err := exec.Command(updater, "extract-compat").CombinedOutput(); err != nil {
			return "", fmt.Errorf("trust extract-compat failed: %v (%s)", err, strings.TrimSpace(string(out)))
		}
		return linuxArchCertPath + " (p11-kit)", nil
	}

	return "", fmt.Errorf("could not find update-ca-certificates, update-ca-trust, or trust; manually import %s", ca.CertPath())
}

func untrustLinux() (string, error) {
	removed := []string{}
	for _, p := range []string{linuxDebianCertPath, linuxRHELCertPath, linuxArchCertPath} {
		if err := os.Remove(p); err == nil {
			removed = append(removed, p)
		}
	}
	if updater, err := exec.LookPath("update-ca-certificates"); err == nil {
		_ = exec.Command(updater, "--fresh").Run()
	}
	if updater, err := exec.LookPath("update-ca-trust"); err == nil {
		_ = exec.Command(updater, "extract").Run()
	}
	if updater, err := exec.LookPath("trust"); err == nil {
		_ = exec.Command(updater, "extract-compat").Run()
	}
	if len(removed) == 0 {
		return "no installed Linux system CA file found", nil
	}
	return strings.Join(removed, ", "), nil
}
