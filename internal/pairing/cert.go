// Package pairing manages acasa's pinned self-signed server TLS certificate,
// short-lived single-use QR pairing codes, and per-device revocable tokens for
// companion mobile apps. docs/architecture/device-pairing.md and
// docs/architecture/https.md explain the rules.
package pairing

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/acasaorg/acasa/internal/brand"
)

const (
	certFileName    = "server.crt"
	keyFileName     = "server.key"
	maxCertFileSize = 64 << 10
)

var (
	// ErrCertExpired is returned when a persisted server certificate has expired or is not yet valid.
	ErrCertExpired = errors.New("server TLS certificate is outside its validity window")
	// ErrCertPartial is returned when only one of server.crt/server.key exists on disk.
	ErrCertPartial = errors.New("incomplete TLS certificate/key pair on disk (refusing to silently overwrite)")
	// ErrKeyPermissions is returned when server.key or its directory has loose permissions.
	ErrKeyPermissions = errors.New("TLS key or directory permissions are too permissive")

	hostLabelRe  = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	certCreateMu sync.Mutex
)

// ServerCert holds the loaded TLS certificate and its SHA-256 certificate and
// SPKI public-key fingerprints embedded in pairing QR codes. String/GoString/
// LogValue redact the private key.
type ServerCert struct {
	TLSCert               tls.Certificate
	FingerprintSHA256     string // 64 lowercase hex chars (leaf DER SHA-256)
	SPKIFingerprintSHA256 string // 64 lowercase hex chars (SubjectPublicKeyInfo DER SHA-256)
	NotAfter              time.Time
}

// String redacts the private key.
func (c ServerCert) String() string {
	return fmt.Sprintf("ServerCert{FingerprintSHA256:%s, SPKIFingerprintSHA256:%s, NotAfter:%s}", c.FingerprintSHA256, c.SPKIFingerprintSHA256, c.NotAfter.Format(time.RFC3339))
}

// GoString redacts the private key.
func (c ServerCert) GoString() string { return c.String() }

// LogValue redacts the private key in slog output.
func (c ServerCert) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("fingerprint_sha256", c.FingerprintSHA256),
		slog.String("spki_fingerprint_sha256", c.SPKIFingerprintSHA256),
		slog.Time("not_after", c.NotAfter),
	)
}

// CertFingerprintSHA256 computes the lowercase hex SHA-256 fingerprint of a
// DER-encoded X.509 certificate.
func CertFingerprintSHA256(der []byte) string {
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:])
}

// LoadOrCreateServerCert loads an existing certificate/key pair from dir or
// atomically generates a fresh ECDSA P-256 self-signed certificate pinned by
// companion apps via QR code. All file operations are confined to os.Root with
// O_NOFOLLOW, permission verification, and expired/partial-pair protection.
func LoadOrCreateServerCert(dir, hostname string, localIPs []netip.Addr) (ServerCert, error) {
	return loadOrCreateServerCertAt(dir, hostname, localIPs, time.Now)
}

func loadOrCreateServerCertAt(dir, hostname string, localIPs []netip.Addr, nowFn func() time.Time) (ServerCert, error) {
	certCreateMu.Lock()
	defer certCreateMu.Unlock()

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return ServerCert{}, err
	}
	dirStat, err := os.Lstat(dir)
	if err != nil {
		return ServerCert{}, err
	}
	if !dirStat.IsDir() || dirStat.Mode()&os.ModeSymlink != 0 || dirStat.Mode().Perm()&0o077 != 0 {
		return ServerCert{}, fmt.Errorf("%w: cert directory must be mode 0700 and not a symlink", ErrKeyPermissions)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		return ServerCert{}, err
	}
	defer func() { _ = root.Close() }()

	certPEM, certErr := readRegularNoFollow(root, certFileName, false)
	keyPEM, keyErr := readRegularNoFollow(root, keyFileName, true)
	switch {
	case certErr == nil && keyErr == nil:
		return parseServerCert(certPEM, keyPEM, nowFn().UTC())
	case certErr == nil && errors.Is(keyErr, fs.ErrNotExist):
		return ServerCert{}, fmt.Errorf("%w: %s exists without %s", ErrCertPartial, certFileName, keyFileName)
	case keyErr == nil && errors.Is(certErr, fs.ErrNotExist):
		return ServerCert{}, fmt.Errorf("%w: %s exists without %s", ErrCertPartial, keyFileName, certFileName)
	case certErr != nil && !errors.Is(certErr, fs.ErrNotExist):
		return ServerCert{}, certErr
	case keyErr != nil && !errors.Is(keyErr, fs.ErrNotExist):
		return ServerCert{}, keyErr
	}

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return ServerCert{}, err
	}

	now := nowFn().UTC()
	dnsNames := []string{"localhost"}
	cleanHost := strings.ToLower(strings.TrimSpace(hostname))
	cleanHost = strings.TrimSuffix(cleanHost, ".")
	cleanHost = strings.TrimSuffix(cleanHost, ".local")
	if hostLabelRe.MatchString(cleanHost) && cleanHost != "localhost" {
		dnsNames = append(dnsNames, cleanHost+".local")
	}

	seenIPs := map[netip.Addr]bool{
		netip.MustParseAddr("127.0.0.1"): true,
		netip.MustParseAddr("::1"):       true,
	}
	ips := []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback}
	for _, a := range localIPs {
		u := a.Unmap()
		if !u.IsValid() || u.IsUnspecified() || u.IsMulticast() || seenIPs[u] {
			continue
		}
		seenIPs[u] = true
		ips = append(ips, net.IP(u.AsSlice()))
	}

	// SerialNumber left nil so Go's x509.CreateCertificate generates a positive
	// RFC 5280 compliant random 128-bit serial number. KeyUsage omits
	// KeyEncipherment per RFC 5480 §3 (ECDSA keys sign only).
	// Validity is 820 days to stay compatible with Apple/iOS TLS trust policy
	// limits in addition to raw DER SHA-256 fingerprint pinning.
	tmpl := &x509.Certificate{
		Subject: pkix.Name{
			CommonName:   brand.Name + " Home Server",
			Organization: []string{brand.Name},
		},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.AddDate(0, 0, 820),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              dnsNames,
		IPAddresses:           ips,
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		return ServerCert{}, err
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return ServerCert{}, err
	}
	newCertPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	newKeyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	if err := writeAtomicRootFile(root, keyFileName, newKeyPEM, 0o600); err != nil {
		return ServerCert{}, err
	}
	if err := writeAtomicRootFile(root, certFileName, newCertPEM, 0o644); err != nil {
		_ = root.Remove(keyFileName)
		return ServerCert{}, err
	}
	return parseServerCert(newCertPEM, newKeyPEM, now)
}

func readRegularNoFollow(root *os.Root, name string, requirePrivateMode bool) ([]byte, error) {
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	if requirePrivateMode && st.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%w: %s has mode %#o (must not be group/world accessible)", ErrKeyPermissions, name, st.Mode().Perm())
	}
	if st.Size() > maxCertFileSize {
		return nil, fmt.Errorf("%s exceeds maximum size", name)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxCertFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxCertFileSize {
		return nil, fmt.Errorf("%s exceeds maximum size", name)
	}
	return data, nil
}

func parseServerCert(certPEM, keyPEM []byte, now time.Time) (ServerCert, error) {
	tlsCert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return ServerCert{}, err
	}
	if len(tlsCert.Certificate) == 0 {
		return ServerCert{}, errors.New("empty certificate chain")
	}
	leaf, err := x509.ParseCertificate(tlsCert.Certificate[0])
	if err != nil {
		return ServerCert{}, err
	}
	if now.Before(leaf.NotBefore) || now.After(leaf.NotAfter) {
		return ServerCert{}, fmt.Errorf("%w: valid %s..%s", ErrCertExpired, leaf.NotBefore.Format(time.RFC3339), leaf.NotAfter.Format(time.RFC3339))
	}
	tlsCert.Leaf = leaf
	return ServerCert{
		TLSCert:               tlsCert,
		FingerprintSHA256:     CertFingerprintSHA256(leaf.Raw),
		SPKIFingerprintSHA256: CertFingerprintSHA256(leaf.RawSubjectPublicKeyInfo),
		NotAfter:              leaf.NotAfter.UTC(),
	}, nil
}

func writeAtomicRootFile(root *os.Root, name string, data []byte, mode fs.FileMode) (err error) {
	tmpName := "." + name + "-" + rand.Text()[:12]
	f, err := root.OpenFile(tmpName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = root.Remove(tmpName)
		}
	}()
	if err = f.Chmod(mode); err != nil {
		_ = f.Close()
		return err
	}
	if _, err = f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = root.Rename(tmpName, name); err != nil {
		return err
	}
	dirFile, err := root.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(dirFile.Sync(), dirFile.Close())
}
