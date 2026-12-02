package main

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/binary"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/wind-c/comqtt/v2/mqtt"
	"github.com/wind-c/comqtt/v2/mqtt/listeners"
)

const (
	minColorDistance = 180
	maxColorAttempts = 32
)

type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }
func (s *stringSliceFlag) Set(v string) error {
	*s = append(*s, v)
	return nil
}

func main() {
	var (
		addr       = flag.String("addr", ":1883", "TCP listen address for the MQTT broker")
		topic      = flag.String("topic", "led/color", "MQTT topic to publish LED colors to")
		interval   = flag.Duration("interval", time.Second, "Publish interval for random LED colors")
		qos        = flag.Int("qos", 0, "MQTT QoS level (0, 1, or 2) for color publishes")
		audience   = flag.String("audience", "comqtt", "Expected JWT 'aud' claim (empty disables check)")
		captureDir = flag.String("capture-dir", "", "Directory containing atecc-capture/<serial>/slot-*-public.pem")
		caCert     = flag.String("ca-cert", "", "Optional Root CA PEM file for verifying device certificates")
		pubKeys    stringSliceFlag
	)
	flag.Var(&pubKeys, "public-key", "Trusted P-256 public key PEM/hex file (repeatable)")
	flag.Parse()

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	repoRoot := findRepoRoot()
	resolvedCA := *caCert
	if resolvedCA == "" {
		candidate := filepath.Join(repoRoot, "assets", "root-ca.pem")
		if _, err := os.Stat(candidate); err == nil {
			resolvedCA = candidate
		}
	}
	resolvedCapture := *captureDir
	if resolvedCapture == "" {
		resolvedCapture = filepath.Join(repoRoot, "atecc-capture")
	}

	roots, err := maybeLoadRoots(resolvedCA, logger)
	if err != nil {
		logger.Error("Failed to load Root CA", "path", resolvedCA, "err", err)
		os.Exit(1)
	}

	var trusted []TrustedKey
	for _, pkPath := range pubKeys {
		tk, err := LoadPublicKeyFile(pkPath, "", roots)
		if err != nil {
			logger.Error("Failed to load public key", "path", pkPath, "err", err)
			os.Exit(1)
		}
		trusted = append(trusted, tk)
	}

	discovered, err := DiscoverCapturedKeys(resolvedCapture, roots)
	if err != nil {
		logger.Error("Failed to scan capture directory", "dir", resolvedCapture, "err", err)
		os.Exit(1)
	}
	trusted = append(trusted, discovered...)

	if len(trusted) == 0 && roots == nil {
		logger.Error("No trusted device keys found; capture keys into atecc-capture/ or pass -public-key")
		os.Exit(1)
	}
	for _, k := range trusted {
		logger.Info("Loaded trusted device key", "device", k.DeviceID, "source", k.Label)
	}

	server := mqtt.New(&mqtt.Options{
		InlineClient: true,
		Logger:       logger,
	})

	authHook := NewJWTAuthHook(JWTVerifierConfig{
		Keys:       trusted,
		RootCAs:    roots,
		Audience:   *audience,
		AllowTopic: *topic,
	})
	if err := server.AddHook(authHook, nil); err != nil {
		logger.Error("Failed to register JWT auth hook", "err", err)
		os.Exit(1)
	}

	tcp := listeners.NewTCP("t1", *addr, nil)
	if err := server.AddListener(tcp); err != nil {
		logger.Error("Failed to add TCP listener", "addr", *addr, "err", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		if err := server.Serve(); err != nil {
			logger.Error("CoMQTT server stopped with error", "err", err)
			stop()
		}
	}()

	logger.Info("CoMQTT broker listening with ATECC608A ES256 JWT auth",
		"addr", *addr,
		"topic", *topic,
		"interval", interval.String(),
		"audience", *audience,
	)

	go publishRandomColors(ctx, server, *topic, byte(*qos), *interval, logger)

	<-ctx.Done()
	logger.Info("Shutting down CoMQTT broker...")
	_ = server.Close()
}

func publishRandomColors(
	ctx context.Context,
	server *mqtt.Server,
	topic string,
	qos byte,
	interval time.Duration,
	logger *slog.Logger,
) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	var prev uint32
	hasPrev := false

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			next := randomVividColor()
			if hasPrev {
				for i := 0; i < maxColorAttempts && colorDistance(next, prev) < minColorDistance; i++ {
					next = randomVividColor()
				}
			}
			prev = next
			hasPrev = true

			payload := fmt.Sprintf("#%06X", next)
			if err := server.Publish(topic, []byte(payload), false, qos); err != nil {
				logger.Warn("Publish failed", "topic", topic, "err", err)
				continue
			}
			if server.Clients.Len() > 0 {
				logger.Info("Published random LED color",
					"topic", topic,
					"color", payload,
					"clients", server.Clients.Len(),
				)
			}
		}
	}
}

// randomVividColor picks a bright, saturated random RGB888 color (0x00RRGGBB)
// so each 1-second update produces a clearly visible hue on the RGB LED.
func randomVividColor() uint32 {
	var b [4]byte
	_, _ = rand.Read(b[:])
	v := binary.LittleEndian.Uint32(b[:])

	// Map random hue (0..1535) with high value and saturation to vivid RGB.
	hue := int(v & 0xFFFF) % 1536
	minCh := uint8(0)
	if (v>>16)&0x07 == 0 {
		// Occasionally include pastel/white-ish tints for variety.
		minCh = uint8(64 + ((v >> 20) & 0x3F))
	}
	maxCh := uint8(255)
	span := int(maxCh - minCh)
	frac := (hue % 256) * span / 255

	var r, g, bl uint8
	switch hue / 256 {
	case 0:
		r, g, bl = maxCh, minCh+uint8(frac), minCh
	case 1:
		r, g, bl = maxCh-uint8(frac), maxCh, minCh
	case 2:
		r, g, bl = minCh, maxCh, minCh+uint8(frac)
	case 3:
		r, g, bl = minCh, maxCh-uint8(frac), maxCh
	case 4:
		r, g, bl = minCh+uint8(frac), minCh, maxCh
	default:
		r, g, bl = maxCh, minCh, maxCh-uint8(frac)
	}
	return uint32(r)<<16 | uint32(g)<<8 | uint32(bl)
}

func colorDistance(a, b uint32) int {
	ar, ag, ab := int(uint8(a>>16)), int(uint8(a>>8)), int(uint8(a))
	br, bg, bb := int(uint8(b>>16)), int(uint8(b>>8)), int(uint8(b))
	dr, dg, db := ar-br, ag-bg, ab-bb
	if dr < 0 {
		dr = -dr
	}
	if dg < 0 {
		dg = -dg
	}
	if db < 0 {
		db = -db
	}
	return dr + dg + db
}

func maybeLoadRoots(path string, logger *slog.Logger) (*x509.CertPool, error) {
	if path == "" {
		return nil, nil
	}
	pool, err := LoadRootCAPool(path)
	if err != nil {
		return nil, err
	}
	logger.Info("Loaded Device Root CA", "path", path)
	return pool, nil
}

func findRepoRoot() string {
	wd, err := os.Getwd()
	if err != nil {
		return "."
	}
	dir := wd
	for i := 0; i < 4; i++ {
		if _, err := os.Stat(filepath.Join(dir, "target.yaml")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return wd
}
