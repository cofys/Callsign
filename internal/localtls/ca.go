package localtls

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	caCertFilename = "ca.crt"
	caKeyFilename  = "ca.key"
	caValidYears   = 10
)

// CA holds Callsign's local Root Certificate Authority used to mint trusted
// on-the-fly TLS certificates for local domains on port 443.
type CA struct {
	dir     string
	cert    *x509.Certificate
	key     crypto.Signer
	certPEM []byte
	certDER []byte
}

// DefaultCADir returns the default persistent directory for Callsign's local Root CA.
func DefaultCADir() string {
	if cfgDir, err := os.UserConfigDir(); err == nil && strings.TrimSpace(cfgDir) != "" {
		return filepath.Join(cfgDir, "callsign", "ca")
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		return filepath.Join(home, ".callsign", "ca")
	}
	return filepath.Join(".", ".callsign-ca")
}

// LoadOrCreate loads an existing Root CA from dir, or generates and persists a
// new ECDSA P-256 Root CA if one does not exist yet.
func LoadOrCreate(dir string) (*CA, error) {
	if strings.TrimSpace(dir) == "" {
		dir = DefaultCADir()
	}

	certPath := filepath.Join(dir, caCertFilename)
	keyPath := filepath.Join(dir, caKeyFilename)

	if fileExists(certPath) && fileExists(keyPath) {
		return Load(dir)
	}

	return createAndPersist(dir, certPath, keyPath)
}

// Load reads an existing Root CA certificate and private key from dir.
func Load(dir string) (*CA, error) {
	if strings.TrimSpace(dir) == "" {
		dir = DefaultCADir()
	}
	certPath := filepath.Join(dir, caCertFilename)
	keyPath := filepath.Join(dir, caKeyFilename)

	certPEM, err := os.ReadFile(certPath)
	if err != nil {
		return nil, fmt.Errorf("read CA certificate %s: %w", certPath, err)
	}
	block, _ := pem.Decode(certPEM)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, fmt.Errorf("invalid PEM certificate in %s", certPath)
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse CA certificate %s: %w", certPath, err)
	}
	if !cert.IsCA {
		return nil, fmt.Errorf("certificate in %s is not a CA", certPath)
	}

	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, fmt.Errorf("read CA private key %s: %w", keyPath, err)
	}
	keyBlock, _ := pem.Decode(keyPEM)
	if keyBlock == nil {
		return nil, fmt.Errorf("invalid PEM private key in %s", keyPath)
	}
	signer, err := parsePrivateKey(keyBlock.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse CA private key %s: %w", keyPath, err)
	}

	return &CA{
		dir:     dir,
		cert:    cert,
		key:     signer,
		certPEM: certPEM,
		certDER: block.Bytes,
	}, nil
}

func createAndPersist(dir, certPath, keyPath string) (*CA, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create CA directory %s: %w", dir, err)
	}

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate CA key: %w", err)
	}

	serial, err := randomSerial()
	if err != nil {
		return nil, err
	}

	pubBytes, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		return nil, fmt.Errorf("marshal CA public key: %w", err)
	}
	ski := sha256.Sum256(pubBytes)

	hostLabel := "Local"
	if hn, err := os.Hostname(); err == nil && strings.TrimSpace(hn) != "" {
		hostLabel = strings.TrimSpace(hn)
	}

	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   fmt.Sprintf("Callsign Local Root CA (%s)", hostLabel),
			Organization: []string{"Callsign Local CA"},
		},
		NotBefore:             now.Add(-1 * time.Hour),
		NotAfter:              now.AddDate(caValidYears, 0, 0),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
		SubjectKeyId:          ski[:20],
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		return nil, fmt.Errorf("sign CA certificate: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("parse generated CA certificate: %w", err)
	}

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return nil, fmt.Errorf("marshal CA private key: %w", err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		return nil, fmt.Errorf("write CA private key %s: %w", keyPath, err)
	}
	if err := os.WriteFile(certPath, certPEM, 0o644); err != nil {
		return nil, fmt.Errorf("write CA certificate %s: %w", certPath, err)
	}

	return &CA{
		dir:     dir,
		cert:    cert,
		key:     priv,
		certPEM: certPEM,
		certDER: der,
	}, nil
}

// Dir returns the directory containing ca.crt and ca.key.
func (c *CA) Dir() string { return c.dir }

// CertPath returns the full path to ca.crt.
func (c *CA) CertPath() string { return filepath.Join(c.dir, caCertFilename) }

// KeyPath returns the full path to ca.key.
func (c *CA) KeyPath() string { return filepath.Join(c.dir, caKeyFilename) }

// Certificate returns the parsed x509 Root CA certificate.
func (c *CA) Certificate() *x509.Certificate { return c.cert }

// CertPEM returns a copy of the PEM-encoded Root CA certificate.
func (c *CA) CertPEM() []byte { return append([]byte(nil), c.certPEM...) }

// CertDER returns a copy of the DER-encoded Root CA certificate.
func (c *CA) CertDER() []byte { return append([]byte(nil), c.certDER...) }

// FingerprintSHA256 returns the colon-separated uppercase SHA-256 fingerprint of the Root CA.
func (c *CA) FingerprintSHA256() string {
	sum := sha256.Sum256(c.certDER)
	raw := strings.ToUpper(hex.EncodeToString(sum[:]))
	parts := make([]string, 0, len(raw)/2)
	for i := 0; i+2 <= len(raw); i += 2 {
		parts = append(parts, raw[i:i+2])
	}
	return strings.Join(parts, ":")
}

func randomSerial() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	n, err := rand.Int(rand.Reader, limit)
	if err != nil {
		return nil, fmt.Errorf("generate certificate serial: %w", err)
	}
	return n, nil
}

func parsePrivateKey(der []byte) (crypto.Signer, error) {
	if k, err := x509.ParseECPrivateKey(der); err == nil {
		return k, nil
	}
	if k, err := x509.ParsePKCS8PrivateKey(der); err == nil {
		if s, ok := k.(crypto.Signer); ok {
			return s, nil
		}
	}
	if k, err := x509.ParsePKCS1PrivateKey(der); err == nil {
		return k, nil
	}
	return nil, errors.New("unsupported private key format")
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
