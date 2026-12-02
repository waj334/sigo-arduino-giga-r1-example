package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/wind-c/comqtt/v2/mqtt"
	"github.com/wind-c/comqtt/v2/mqtt/packets"
)

// TrustedKey associates a P-256 public key with an optional device serial / ID.
type TrustedKey struct {
	DeviceID string
	Label    string
	Public   *ecdsa.PublicKey
}

// JWTVerifierConfig configures ES256 JWT verification for connecting MQTT clients.
type JWTVerifierConfig struct {
	Keys       []TrustedKey
	RootCAs    *x509.CertPool
	Audience   string
	ClockSkew  time.Duration
	Now        func() time.Time
	AllowTopic string
}

type jwtHeader struct {
	Alg string   `json:"alg"`
	Typ string   `json:"typ"`
	Kid string   `json:"kid"`
	X5C []string `json:"x5c"`
}

type jwtClaims struct {
	Issuer    string `json:"iss"`
	Subject   string `json:"sub"`
	Audience  string `json:"aud"`
	IssuedAt  int64  `json:"iat"`
	ExpiresAt int64  `json:"exp"`
	NotBefore int64  `json:"nbf"`
}

// JWTAuthHook is a custom CoMQTT authentication and ACL hook that authenticates
// MQTT clients using ATECC608A-signed ES256 JWTs.
type JWTAuthHook struct {
	mqtt.HookBase
	cfg JWTVerifierConfig
}

func NewJWTAuthHook(cfg JWTVerifierConfig) *JWTAuthHook {
	if cfg.ClockSkew == 0 {
		cfg.ClockSkew = 60 * time.Second
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &JWTAuthHook{cfg: cfg}
}

func (h *JWTAuthHook) ID() string {
	return "atecc-jwt-auth"
}

func (h *JWTAuthHook) Provides(b byte) bool {
	switch b {
	case mqtt.OnConnectAuthenticate,
		mqtt.OnACLCheck,
		mqtt.OnSessionEstablished,
		mqtt.OnSubscribed,
		mqtt.OnDisconnect:
		return true
	default:
		return false
	}
}

func (h *JWTAuthHook) OnConnectAuthenticate(cl *mqtt.Client, pk packets.Packet) bool {
	token := extractToken(pk)
	if token == "" {
		h.logWarn("MQTT connect rejected: missing JWT", "client", cl.ID, "remote", cl.Net.Remote)
		return false
	}

	claims, keyLabel, err := h.VerifyToken(token, string(pk.Connect.Username))
	if err != nil {
		h.logWarn("MQTT JWT authentication failed", "client", cl.ID, "remote", cl.Net.Remote, "err", err)
		return false
	}

	h.logInfo("MQTT client authenticated via ES256 JWT",
		"client", cl.ID,
		"remote", cl.Net.Remote,
		"sub", claims.Subject,
		"key", keyLabel,
		"exp", claims.ExpiresAt,
	)
	return true
}

func (h *JWTAuthHook) OnACLCheck(cl *mqtt.Client, topic string, write bool) bool {
	if cl.Net.Inline {
		return true
	}
	if !write {
		if h.cfg.AllowTopic == "" || topic == h.cfg.AllowTopic || strings.HasPrefix(topic, "devices/"+cl.ID+"/") {
			return true
		}
	}
	if write && strings.HasPrefix(topic, "devices/"+cl.ID+"/") {
		return true
	}
	return false
}

func (h *JWTAuthHook) OnSessionEstablished(cl *mqtt.Client, pk packets.Packet) {
	h.logInfo("MQTT session established", "client", cl.ID, "remote", cl.Net.Remote, "clean", pk.Connect.Clean)
}

func (h *JWTAuthHook) OnSubscribed(cl *mqtt.Client, pk packets.Packet, reasonCodes []byte, _ []int) {
	for i, f := range pk.Filters {
		var rc byte
		if i < len(reasonCodes) {
			rc = reasonCodes[i]
		}
		h.logInfo("Client subscribed", "client", cl.ID, "filter", f.Filter, "qos", rc)
	}
}

func (h *JWTAuthHook) OnDisconnect(cl *mqtt.Client, err error, expire bool) {
	h.logInfo("MQTT client disconnected", "client", cl.ID, "remote", cl.Net.Remote, "expire", expire, "err", err)
}

func (h *JWTAuthHook) VerifyToken(token, username string) (jwtClaims, string, error) {
	var claims jwtClaims

	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != 3 {
		return claims, "", errors.New("malformed JWT: expected 3 dot-separated segments")
	}

	hdrBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return claims, "", fmt.Errorf("invalid JWT header encoding: %w", err)
	}
	var hdr jwtHeader
	if err := json.Unmarshal(hdrBytes, &hdr); err != nil {
		return claims, "", fmt.Errorf("invalid JWT header JSON: %w", err)
	}
	if hdr.Alg != "ES256" {
		return claims, "", fmt.Errorf("unsupported JWT alg %q (want ES256)", hdr.Alg)
	}
	if hdr.Typ != "" && !strings.EqualFold(hdr.Typ, "JWT") {
		return claims, "", fmt.Errorf("unexpected JWT typ %q", hdr.Typ)
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return claims, "", fmt.Errorf("invalid JWT payload encoding: %w", err)
	}
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return claims, "", fmt.Errorf("invalid JWT payload JSON: %w", err)
	}

	sigBytes, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return claims, "", fmt.Errorf("invalid JWT signature encoding: %w", err)
	}
	if len(sigBytes) != 64 {
		return claims, "", fmt.Errorf("invalid ES256 signature length %d (want 64)", len(sigBytes))
	}

	now := h.cfg.Now()
	skewSec := int64(h.cfg.ClockSkew / time.Second)
	if claims.ExpiresAt == 0 {
		return claims, "", errors.New("missing exp claim")
	}
	if now.Unix() > claims.ExpiresAt+skewSec {
		return claims, "", fmt.Errorf("JWT expired at %d (now %d)", claims.ExpiresAt, now.Unix())
	}
	if claims.IssuedAt > 0 && claims.IssuedAt > now.Unix()+skewSec {
		return claims, "", fmt.Errorf("JWT iat %d is in the future (now %d)", claims.IssuedAt, now.Unix())
	}
	if claims.NotBefore > 0 && claims.NotBefore > now.Unix()+skewSec {
		return claims, "", fmt.Errorf("JWT nbf %d is not yet valid (now %d)", claims.NotBefore, now.Unix())
	}
	if h.cfg.Audience != "" && claims.Audience != h.cfg.Audience {
		return claims, "", fmt.Errorf("JWT aud %q does not match %q", claims.Audience, h.cfg.Audience)
	}
	if username != "" && username != "jwt" && claims.Subject != "" && username != claims.Subject {
		return claims, "", fmt.Errorf("MQTT username %q does not match JWT sub %q", username, claims.Subject)
	}

	candidates, err := h.candidateKeys(hdr, claims, now)
	if err != nil {
		return claims, "", err
	}
	if len(candidates) == 0 {
		return claims, "", errors.New("no trusted P-256 device public keys configured")
	}

	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r := new(big.Int).SetBytes(sigBytes[:32])
	s := new(big.Int).SetBytes(sigBytes[32:])

	for _, cand := range candidates {
		if ecdsa.Verify(cand.Public, digest[:], r, s) {
			return claims, cand.Label, nil
		}
	}
	return claims, "", errors.New("ES256 signature verification failed against trusted keys")
}

func (h *JWTAuthHook) candidateKeys(hdr jwtHeader, claims jwtClaims, now time.Time) ([]TrustedKey, error) {
	// If an x5c chain is present and a Root CA pool is configured, validate the leaf cert.
	if len(hdr.X5C) > 0 && h.cfg.RootCAs != nil {
		der, err := base64.StdEncoding.DecodeString(hdr.X5C[0])
		if err != nil {
			return nil, fmt.Errorf("invalid x5c certificate base64: %w", err)
		}
		leaf, err := x509.ParseCertificate(der)
		if err != nil {
			return nil, fmt.Errorf("invalid x5c leaf certificate: %w", err)
		}
		intermediates := x509.NewCertPool()
		for _, raw := range hdr.X5C[1:] {
			ider, err := base64.StdEncoding.DecodeString(raw)
			if err != nil {
				return nil, fmt.Errorf("invalid x5c intermediate base64: %w", err)
			}
			icert, err := x509.ParseCertificate(ider)
			if err != nil {
				return nil, fmt.Errorf("invalid x5c intermediate certificate: %w", err)
			}
			intermediates.AddCert(icert)
		}
		if _, err := leaf.Verify(x509.VerifyOptions{
			Roots:         h.cfg.RootCAs,
			Intermediates: intermediates,
			CurrentTime:   now,
			KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
		}); err != nil {
			return nil, fmt.Errorf("x5c certificate verification failed: %w", err)
		}
		pub, ok := leaf.PublicKey.(*ecdsa.PublicKey)
		if !ok || pub.Curve != elliptic.P256() {
			return nil, errors.New("x5c leaf public key is not P-256")
		}
		return []TrustedKey{{
			DeviceID: leaf.Subject.CommonName,
			Label:    "x5c:" + leaf.Subject.String(),
			Public:   pub,
		}}, nil
	}

	sub := claims.Subject
	if sub == "" {
		sub = claims.Issuer
	}
	if sub != "" {
		var matched []TrustedKey
		for _, k := range h.cfg.Keys {
			if k.DeviceID == "" || strings.EqualFold(k.DeviceID, sub) {
				matched = append(matched, k)
			}
		}
		if len(matched) > 0 {
			return matched, nil
		}
	}
	return h.cfg.Keys, nil
}

func extractToken(pk packets.Packet) string {
	if len(pk.Connect.Password) > 0 {
		tok := strings.TrimSpace(string(pk.Connect.Password))
		if strings.HasPrefix(strings.ToLower(tok), "bearer ") {
			tok = strings.TrimSpace(tok[7:])
		}
		return tok
	}
	if strings.EqualFold(pk.Properties.AuthenticationMethod, "JWT") && len(pk.Properties.AuthenticationData) > 0 {
		return strings.TrimSpace(string(pk.Properties.AuthenticationData))
	}
	return ""
}

func (h *JWTAuthHook) logInfo(msg string, args ...any) {
	if h.Log != nil {
		h.Log.Info(msg, args...)
	} else {
		slog.Info(msg, args...)
	}
}

func (h *JWTAuthHook) logWarn(msg string, args ...any) {
	if h.Log != nil {
		h.Log.Warn(msg, args...)
	} else {
		slog.Warn(msg, args...)
	}
}

// LoadRootCAPool loads an optional PEM root CA bundle for verifying device certificates.
func LoadRootCAPool(path string) (*x509.CertPool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(data) {
		return nil, fmt.Errorf("no CA certificates parsed from %s", path)
	}
	return pool, nil
}

// LoadPublicKeyFile loads a P-256 public key from a SubjectPublicKeyInfo PEM
// file, an X.509 CERTIFICATE PEM file (optionally verified against roots), or
// a 128-hex-character raw X||Y string.
func LoadPublicKeyFile(path string, deviceID string, roots *x509.CertPool) (TrustedKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return TrustedKey{}, err
	}
	return ParseTrustedKey(data, path, deviceID, roots)
}

// ParseTrustedKey parses a P-256 public key from PEM (PUBLIC KEY or CERTIFICATE) or raw hex.
func ParseTrustedKey(data []byte, label, deviceID string, roots *x509.CertPool) (TrustedKey, error) {
	block, _ := pem.Decode(data)
	if block != nil {
		switch block.Type {
		case "PUBLIC KEY":
			anyPub, err := x509.ParsePKIXPublicKey(block.Bytes)
			if err != nil {
				return TrustedKey{}, err
			}
			pub, ok := anyPub.(*ecdsa.PublicKey)
			if !ok || pub.Curve != elliptic.P256() {
				return TrustedKey{}, fmt.Errorf("%s: public key is not P-256", label)
			}
			return TrustedKey{DeviceID: deviceID, Label: label, Public: pub}, nil

		case "CERTIFICATE":
			cert, err := x509.ParseCertificate(block.Bytes)
			if err != nil {
				return TrustedKey{}, err
			}
			if roots != nil {
				if _, err := cert.Verify(x509.VerifyOptions{
					Roots:     roots,
					KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
				}); err != nil {
					return TrustedKey{}, fmt.Errorf("%s: certificate failed CA verification: %w", label, err)
				}
			}
			pub, ok := cert.PublicKey.(*ecdsa.PublicKey)
			if !ok || pub.Curve != elliptic.P256() {
				return TrustedKey{}, fmt.Errorf("%s: certificate public key is not P-256", label)
			}
			return TrustedKey{DeviceID: deviceID, Label: label, Public: pub}, nil
		}
	}

	trimmed := strings.TrimSpace(string(data))
	raw, err := hex.DecodeString(trimmed)
	if err != nil || len(raw) != 64 {
		return TrustedKey{}, fmt.Errorf("%s: unsupported public key format", label)
	}
	pub := &ecdsa.PublicKey{
		Curve: elliptic.P256(),
		X:     new(big.Int).SetBytes(raw[:32]),
		Y:     new(big.Int).SetBytes(raw[32:]),
	}
	return TrustedKey{DeviceID: deviceID, Label: label, Public: pub}, nil
}

// DiscoverCapturedKeys scans captureDir/<serial>/slot-*-cert.pem and
// slot-*-public.pem produced by tools/capture_atecc.py and tools/certificates.py.
func DiscoverCapturedKeys(captureDir string, roots *x509.CertPool) ([]TrustedKey, error) {
	entries, err := os.ReadDir(captureDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}

	var keys []TrustedKey
	seen := make(map[string]bool)

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		serial := entry.Name()
		devDir := filepath.Join(captureDir, serial)

		// Prefer CA-issued device certificates first, then raw captured public keys.
		patterns := []string{
			filepath.Join(devDir, "slot-*-cert.pem"),
			filepath.Join(devDir, "slot-*-public.pem"),
		}
		for _, pat := range patterns {
			matches, _ := filepath.Glob(pat)
			for _, m := range matches {
				tk, err := LoadPublicKeyFile(m, serial, roots)
				if err != nil {
					continue
				}
				fp := fmt.Sprintf("%s:%x:%x", serial, tk.Public.X.Bytes(), tk.Public.Y.Bytes())
				if !seen[fp] {
					seen[fp] = true
					keys = append(keys, tk)
				}
			}
		}
	}
	return keys, nil
}
