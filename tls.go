package main

import (
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	"errors"
	"fmt"
	"time"

	"github.com/waj334/sigo-arduino-giga-r1-example/provision"

	"pkg.si-go.dev/drivers/microchip/cryptoauth/tlsadapter"
)

//go:embed assets/roots.pem
var rootCAsPEM []byte

func configureTLS() (*tls.Config, error) {
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(rootCAsPEM) {
		return nil, errors.New("tls: failed to parse embedded root CAs")
	}

	dev, err := openSecureElement()
	if err != nil {
		return nil, fmt.Errorf("ATECC608A init: %w", err)
	}

	// Check the lock state and exercise RANDOM before registering TLS hooks.
	// An unlocked configuration makes RANDOM return a fixed test pattern.
	entropy := tlsadapter.EntropySource(dev)
	var probe [32]byte
	if err := entropy(probe[:]); err != nil {
		return nil, fmt.Errorf("ATECC608A entropy: %w", err)
	}

	// TempKey holds the ephemeral ECDH private key. Keep this device instance
	// alive through the hooks, and avoid other commands that overwrite TempKey.
	// STM32H747 has no HASH processor; leave the SHA256 hook nil so Mbed TLS
	// hashes locally instead of sending TLS transcript data over I2C.
	tls.SetEntropySource(entropy)
	tls.SetCryptoProvider(tlsadapter.CryptoProvider(dev))
	serial := dev.SerialNumber()
	fmt.Printf("ATECC608A serial=%s: TLS entropy and P-256 offload enabled\n", provision.Hex(serial[:]))

	return &tls.Config{
		RootCAs:        roots,
		SkipTimeVerify: true, // Enabled until wall-clock time is synced from trace response.
		SessionCache:   tls.NewLRUClientSessionCache(4),
	}, nil
}

// parseTraceTimestamp extracts the integer Unix seconds from a "ts=<sec>.<ms>"
// line in Cloudflare's /cdn-cgi/trace response.
func parseTraceTimestamp(body []byte) (int64, bool) {
	const prefix = "ts="
	for i := 0; i < len(body); {
		lineStart := i
		for i < len(body) && body[i] != '\n' {
			i++
		}
		line := body[lineStart:i]
		if i < len(body) && body[i] == '\n' {
			i++
		}
		if len(line) > len(prefix) && string(line[:len(prefix)]) == prefix {
			var sec int64
			digits := 0
			for j := len(prefix); j < len(line); j++ {
				ch := line[j]
				if ch >= '0' && ch <= '9' {
					sec = sec*10 + int64(ch-'0')
					digits++
				} else {
					break
				}
			}
			if digits > 0 {
				return sec, true
			}
		}
	}
	return 0, false
}

func setWallClockFromUnix(unixSec int64) {
	anchorMono := time.Now()
	tls.SetTimeSource(func() int64 {
		elapsed := time.Since(anchorMono) / time.Second
		return unixSec + int64(elapsed)
	})
}

func tlsVersionName(v uint16) string {
	switch v {
	case tls.VersionTLS12:
		return "TLS 1.2"
	case tls.VersionTLS13:
		return "TLS 1.3"
	default:
		return "unknown"
	}
}
