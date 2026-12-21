// SPDX-License-Identifier: GPL-3.0-or-later

package installer

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"strconv"
	"strings"
	"time"
)

const pbkdf2Iterations = 210000

// MasterKeyInfo represents the generated LUKS2 recovery/unlock passphrase kept in RAM during installation.
type MasterKeyInfo struct {
	Passphrase  string `json:"passphrase"`
	KeyID       string `json:"key_id"`
	NodeID      string `json:"node_id"`
	GeneratedAt string `json:"generated_at"`
}

// GenerateMasterKey produces a 256-bit random passphrase formatted in 8-hex-character groups.
func GenerateMasterKey() (*MasterKeyInfo, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, fmt.Errorf("read random bytes: %w", err)
	}
	hexStr := strings.ToUpper(hex.EncodeToString(raw))
	groups := make([]string, 0, 8)
	for i := 0; i < len(hexStr); i += 8 {
		groups = append(groups, hexStr[i:i+8])
	}
	passphrase := strings.Join(groups, "-")
	sum := sha256.Sum256([]byte(passphrase))
	return &MasterKeyInfo{
		Passphrase:  passphrase,
		KeyID:       hex.EncodeToString(sum[:4]),
		NodeID:      GenerateNodeID(),
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
	}, nil
}

// MasterKeyFilename builds a sanitized per-device filename containing hostname and node ID.
func MasterKeyFilename(hostname, nodeID string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(hostname) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
		}
	}
	safeHost := b.String()
	if safeHost == "" {
		safeHost = "puq-nas"
	}
	if strings.TrimSpace(nodeID) == "" {
		nodeID = "unknown"
	}
	return fmt.Sprintf("puqnas-%s-%s.key", safeHost, nodeID)
}

// HashPasswordPBKDF2 hashes a password using PBKDF2-HMAC-SHA256 with a 16-byte random salt.
func HashPasswordPBKDF2(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("read random salt: %w", err)
	}
	dk := pbkdf2SHA256([]byte(password), salt, pbkdf2Iterations, 32)
	return fmt.Sprintf("pbkdf2-sha256$%d$%s$%s", pbkdf2Iterations, hex.EncodeToString(salt), hex.EncodeToString(dk)), nil
}

// VerifyPasswordPBKDF2 validates a password against a stored pbkdf2-sha256 hash string.
func VerifyPasswordPBKDF2(password, encoded string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" {
		return false
	}
	iters, err := strconv.Atoi(parts[1])
	if err != nil || iters < 10000 {
		return false
	}
	salt, err := hex.DecodeString(parts[2])
	if err != nil || len(salt) < 8 {
		return false
	}
	expectedDK, err := hex.DecodeString(parts[3])
	if err != nil || len(expectedDK) == 0 {
		return false
	}
	actualDK := pbkdf2SHA256([]byte(password), salt, iters, len(expectedDK))
	return subtle.ConstantTimeCompare(actualDK, expectedDK) == 1
}

// pbkdf2SHA256 implements RFC 8018 PBKDF2 with HMAC-SHA256 using only the Go standard library.
func pbkdf2SHA256(password, salt []byte, iter, keyLen int) []byte {
	const hLen = 32
	numBlocks := (keyLen + hLen - 1) / hLen
	var dk []byte
	for block := 1; block <= numBlocks; block++ {
		prf := hmac.New(sha256.New, password)
		prf.Write(salt)
		prf.Write([]byte{byte(block >> 24), byte(block >> 16), byte(block >> 8), byte(block)})
		u := prf.Sum(nil)
		t := make([]byte, len(u))
		copy(t, u)

		for i := 2; i <= iter; i++ {
			prf.Reset()
			prf.Write(u)
			u = prf.Sum(u[:0])
			for j := range t {
				t[j] ^= u[j]
			}
		}
		dk = append(dk, t...)
	}
	return dk[:keyLen]
}

// GenerateSelfSignedTLS creates an ECDSA P-256 self-signed certificate and private key in PEM format.
func GenerateSelfSignedTLS(hostname string) (certPEM, keyPEM []byte, err error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("generate ECDSA key: %w", err)
	}

	serialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, serialLimit)
	if err != nil {
		return nil, nil, fmt.Errorf("generate serial: %w", err)
	}

	if hostname == "" {
		hostname = "puq-nas"
	}
	dnsNames := []string{"localhost"}
	if hostname != "localhost" {
		dnsNames = append([]string{hostname}, dnsNames...)
	}
	ipAddrs := []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")}
	if addrs, aErr := net.InterfaceAddrs(); aErr == nil {
		for _, a := range addrs {
			if ipNet, ok := a.(*net.IPNet); ok && ipNet.IP != nil && !ipNet.IP.IsLoopback() {
				ipAddrs = append(ipAddrs, ipNet.IP)
			}
		}
	}

	now := time.Now().UTC()
	tmpl := x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:         hostname,
			Organization:       []string{"PUQ-NAS Local CA"},
			OrganizationalUnit: []string{"Self-signed certificate"},
		},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.Add(10 * 365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              dnsNames,
		IPAddresses:           ipAddrs,
	}

	derBytes, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
	if err != nil {
		return nil, nil, fmt.Errorf("create certificate: %w", err)
	}

	privBytes, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return nil, nil, fmt.Errorf("marshal private key: %w", err)
	}

	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: derBytes})
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: privBytes})
	return certPEM, keyPEM, nil
}

// GenerateNodeID returns a random UUIDv4 string identifying a PUQ-NAS node.
func GenerateNodeID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
