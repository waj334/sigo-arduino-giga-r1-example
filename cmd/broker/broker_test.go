package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/wind-c/comqtt/v2/mqtt"
	"github.com/wind-c/comqtt/v2/mqtt/listeners"
	"github.com/wind-c/comqtt/v2/mqtt/packets"
)

func signTestJWT(t *testing.T, priv *ecdsa.PrivateKey, claims map[string]any) string {
	t.Helper()
	hdrJSON, err := json.Marshal(map[string]string{"alg": "ES256", "typ": "JWT"})
	if err != nil {
		t.Fatal(err)
	}
	claimsJSON, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	signingInput := base64.RawURLEncoding.EncodeToString(hdrJSON) + "." + base64.RawURLEncoding.EncodeToString(claimsJSON)
	sum := sha256.Sum256([]byte(signingInput))
	r, s, err := ecdsa.Sign(rand.Reader, priv, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	var sig [64]byte
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig[:])
}

func TestJWTAuthHookVerification(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	wrongPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	fixedNow := time.Unix(1_764_600_000, 0)
	hook := NewJWTAuthHook(JWTVerifierConfig{
		Keys: []TrustedKey{{
			DeviceID: "0123badfc92d6306ee",
			Label:    "test-slot-0",
			Public:   &priv.PublicKey,
		}},
		Audience:   "comqtt",
		ClockSkew:  30 * time.Second,
		Now:        func() time.Time { return fixedNow },
		AllowTopic: "led/color",
	})

	validTok := signTestJWT(t, priv, map[string]any{
		"iss": "0123badfc92d6306ee",
		"sub": "0123badfc92d6306ee",
		"aud": "comqtt",
		"iat": fixedNow.Unix(),
		"exp": fixedNow.Add(5 * time.Minute).Unix(),
	})
	if _, _, err := hook.VerifyToken(validTok, "0123badfc92d6306ee"); err != nil {
		t.Fatalf("expected valid token to pass, got: %v", err)
	}

	// Wrong key must fail.
	badSigTok := signTestJWT(t, wrongPriv, map[string]any{
		"sub": "0123badfc92d6306ee",
		"aud": "comqtt",
		"iat": fixedNow.Unix(),
		"exp": fixedNow.Add(5 * time.Minute).Unix(),
	})
	if _, _, err := hook.VerifyToken(badSigTok, "0123badfc92d6306ee"); err == nil {
		t.Fatal("expected token signed with untrusted key to fail")
	}

	// Expired token must fail.
	expiredTok := signTestJWT(t, priv, map[string]any{
		"sub": "0123badfc92d6306ee",
		"aud": "comqtt",
		"iat": fixedNow.Add(-10 * time.Minute).Unix(),
		"exp": fixedNow.Add(-2 * time.Minute).Unix(),
	})
	if _, _, err := hook.VerifyToken(expiredTok, "0123badfc92d6306ee"); err == nil {
		t.Fatal("expected expired token to fail")
	}

	// Wrong audience must fail.
	badAudTok := signTestJWT(t, priv, map[string]any{
		"sub": "0123badfc92d6306ee",
		"aud": "other",
		"iat": fixedNow.Unix(),
		"exp": fixedNow.Add(5 * time.Minute).Unix(),
	})
	if _, _, err := hook.VerifyToken(badAudTok, "0123badfc92d6306ee"); err == nil {
		t.Fatal("expected wrong audience token to fail")
	}
}

func TestBrokerEndToEndPublishWithJWTAuth(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	server := mqtt.New(&mqtt.Options{InlineClient: true})
	hook := NewJWTAuthHook(JWTVerifierConfig{
		Keys: []TrustedKey{{
			DeviceID: "0123badfc92d6306ee",
			Label:    "sim-slot-0",
			Public:   &priv.PublicKey,
		}},
		Audience:   "comqtt",
		AllowTopic: "led/color",
	})
	if err := server.AddHook(hook, nil); err != nil {
		t.Fatal(err)
	}
	if err := server.AddListener(listeners.NewTCP("t1", addr, nil)); err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve() }()
	defer server.Close()

	time.Sleep(50 * time.Millisecond)

	// 1. Unauthenticated MQTT v5 client must be rejected.
	unauthConn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer unauthConn.Close()
	sendMQTT5Connect(t, unauthConn, "unauth", "", nil)
	rc := readMQTT5ConnackCode(t, unauthConn)
	if rc < 0x80 {
		t.Fatalf("expected error CONNACK reason code for unauthenticated client, got 0x%02x", rc)
	}

	// 2. Authenticated MQTT v5 client with ES256 JWT connects, subscribes, and receives published color.
	tok := signTestJWT(t, priv, map[string]any{
		"iss": "0123badfc92d6306ee",
		"sub": "0123badfc92d6306ee",
		"aud": "comqtt",
		"iat": time.Now().Unix(),
		"exp": time.Now().Add(5 * time.Minute).Unix(),
	})
	authConn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer authConn.Close()
	sendMQTT5Connect(t, authConn, "0123badfc92d6306ee", "0123badfc92d6306ee", []byte(tok))
	if rc := readMQTT5ConnackCode(t, authConn); rc != 0x00 {
		t.Fatalf("expected CONNACK success (0x00), got 0x%02x", rc)
	}

	// Subscribe to led/color (MQTT v5 SUBSCRIBE packet).
	subPkt := packets.Packet{
		FixedHeader:     packets.FixedHeader{Type: packets.Subscribe, Qos: 1},
		ProtocolVersion: 5,
		PacketID:        1,
		Filters:         packets.Subscriptions{{Filter: "led/color", Qos: 0}},
	}
	writePacket(t, authConn, &subPkt)
	expectPacketType(t, authConn, packets.Suback)

	// Publish a random color from the broker and verify delivery.
	wantColor := fmt.Sprintf("#%06X", randomVividColor())
	if err := server.Publish("led/color", []byte(wantColor), false, 0); err != nil {
		t.Fatal(err)
	}

	_ = authConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	fh, body := readRawPacket(t, authConn)
	if fh.Type != packets.Publish {
		t.Fatalf("expected PUBLISH, got packet type %d", fh.Type)
	}
	rx := packets.Packet{FixedHeader: fh, ProtocolVersion: 5}
	if err := rx.PublishDecode(body); err != nil {
		t.Fatal(err)
	}
	if rx.TopicName != "led/color" || string(rx.Payload) != wantColor {
		t.Fatalf("got publish %s=%q, want led/color=%q", rx.TopicName, string(rx.Payload), wantColor)
	}
}

func sendMQTT5Connect(t *testing.T, conn net.Conn, clientID, user string, pass []byte) {
	t.Helper()
	pk := packets.Packet{
		FixedHeader:     packets.FixedHeader{Type: packets.Connect},
		ProtocolVersion: 5,
		Connect: packets.ConnectParams{
			ProtocolName:     []byte("MQTT"),
			Clean:            true,
			Keepalive:        30,
			ClientIdentifier: clientID,
			UsernameFlag:     user != "",
			Username:         []byte(user),
			PasswordFlag:     len(pass) > 0,
			Password:         pass,
		},
	}
	writePacket(t, conn, &pk)
}

func writePacket(t *testing.T, conn net.Conn, pk *packets.Packet) {
	t.Helper()
	var buf packetsBuffer
	var err error
	switch pk.FixedHeader.Type {
	case packets.Connect:
		err = pk.ConnectEncode(&buf.b)
	case packets.Subscribe:
		err = pk.SubscribeEncode(&buf.b)
	default:
		t.Fatalf("unsupported packet type %d", pk.FixedHeader.Type)
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(buf.b.Bytes()); err != nil {
		t.Fatal(err)
	}
}

func readMQTT5ConnackCode(t *testing.T, conn net.Conn) byte {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	fh, body := readRawPacket(t, conn)
	if fh.Type != packets.Connack {
		t.Fatalf("expected CONNACK, got type %d", fh.Type)
	}
	if len(body) < 2 {
		t.Fatalf("short CONNACK body len=%d", len(body))
	}
	return body[1]
}

func expectPacketType(t *testing.T, conn net.Conn, want byte) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	fh, _ := readRawPacket(t, conn)
	if fh.Type != want {
		t.Fatalf("expected packet type %d, got %d", want, fh.Type)
	}
}

func readRawPacket(t *testing.T, conn net.Conn) (packets.FixedHeader, []byte) {
	t.Helper()
	var fh packets.FixedHeader
	var b [1]byte
	if _, err := conn.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	fh.Type = b[0] >> 4
	fh.Dup = (b[0] & 0x08) != 0
	fh.Qos = (b[0] >> 1) & 0x03
	fh.Retain = (b[0] & 0x01) != 0

	mult := 1
	rem := 0
	for {
		if _, err := conn.Read(b[:]); err != nil {
			t.Fatal(err)
		}
		rem += int(b[0]&0x7F) * mult
		if b[0]&0x80 == 0 {
			break
		}
		mult *= 128
	}
	fh.Remaining = rem
	body := make([]byte, rem)
	read := 0
	for read < rem {
		n, err := conn.Read(body[read:])
		if err != nil {
			t.Fatal(err)
		}
		read += n
	}
	return fh, body
}
