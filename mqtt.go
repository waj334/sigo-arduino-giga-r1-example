package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/mqtt"
	"os"
	"sync/atomic"
	"time"

	"github.com/waj334/sigo-arduino-giga-r1-example/provision"
	"pkg.si-go.dev/drivers/microchip/cryptoauth/jwt"
)

const mqttContentTypeJSON = "application/json"

// mqttStatusMessage is published as retained JSON on devices/<serial>/status
// (both on connect and via MQTT 5.0 Last Will on unexpected disconnect).
type mqttStatusMessage struct {
	Device string `json:"device"`
	Online bool   `json:"online"`
	Unix   int64  `json:"unix,omitzero"`
}

// mqttTelemetryMessage is published periodically on devices/<serial>/telemetry
// using zero-allocation json.MarshalAppend.
type mqttTelemetryMessage struct {
	Device     string      `json:"device"`
	Seq        uint32      `json:"seq"`
	UptimeMs   uint64      `json:"uptime_ms"`
	Unix       int64       `json:"unix"`
	RSSI       int32       `json:"rssi_dbm,omitzero"`
	Color      rgbHexColor `json:"color"`
	Brightness uint8       `json:"brightness"`
	ActivePWM  uint8       `json:"active_pwm"`
	RxMessages uint32      `json:"rx_messages"`
}

// mqttCommandAck is returned on MQTT 5.0 Request/Response commands when the
// publisher supplies a ResponseTopic.
type mqttCommandAck struct {
	OK         bool        `json:"ok"`
	Color      rgbHexColor `json:"color"`
	Brightness uint8       `json:"brightness"`
	ActivePWM  uint8       `json:"active_pwm"`
}

var (
	mqttRxBuf        [1024]byte
	mqttTxBuf        [1024]byte
	mqttJWTBuf       [384]byte
	mqttLogBuf       [192]byte
	mqttWillBuf      [96]byte
	mqttStatusBuf    [96]byte
	mqttTelemetryBuf [256]byte
	mqttAckBuf       [128]byte

	mqttRxCount          uint32 // atomic count of received MQTT messages
	mqttTxTelemetryCount uint32 // atomic count of published JSON telemetry frames

	mqttClient mqtt.Client[*net.TCPConn, mqtt.NoopStorage]
)

func warmupMQTTJSONCodecs() {
	json.Warmup[mqttStatusMessage]()
	json.Warmup[mqttTelemetryMessage]()
	json.Warmup[mqttCommandAck]()
	json.Warmup[ledJSONPayload]()
	json.Warmup[pwmJSONPayload]()
}

func signDeviceJWT(dev *secureElementDevice, serialHex string) ([]byte, error) {
	var tok jwt.Token
	if err := tok.Init(mqttJWTBuf[:]); err != nil {
		return nil, err
	}

	now := time.Now().Unix()
	if err := tok.AddClaimString("iss", serialHex); err != nil {
		return nil, err
	}
	if err := tok.AddClaimString("sub", serialHex); err != nil {
		return nil, err
	}
	if err := tok.AddClaimString("aud", mqttJWTAudience); err != nil {
		return nil, err
	}
	if err := tok.AddClaimNumeric("iat", now); err != nil {
		return nil, err
	}
	if err := tok.AddClaimNumeric("exp", now+mqttJWTLifetimeSec); err != nil {
		return nil, err
	}

	return jwt.Finalize(&tok, dev, mqttJWTSlot)
}

func onMQTTMessage(msg *mqtt.Message) {
	atomic.AddUint32(&mqttRxCount, 1)

	// Write each received MQTT message to the terminal output (on-screen Console + UART)
	// using a single static scratch buffer with zero heap allocations.
	n := copy(mqttLogBuf[:], "MQTT [")
	n += copy(mqttLogBuf[n:], msg.TopicBytes)
	n += copy(mqttLogBuf[n:], "]: ")
	maxPayload := len(mqttLogBuf) - n - 1
	if len(msg.Payload) <= maxPayload {
		n += copy(mqttLogBuf[n:], msg.Payload)
	} else if maxPayload > 0 {
		n += copy(mqttLogBuf[n:], msg.Payload[:maxPayload])
	}
	mqttLogBuf[n] = '\n'
	n++
	_, _ = os.Stdout.Write(mqttLogBuf[:n])

	handled := false
	if pwmCmd, ok := parsePWMCommand(msg.Payload); ok {
		handled = applyPWMCommand(pwmCmd)
	} else if ledCmd, ok := parseLEDCommand(msg.Payload); ok {
		handled = true
		if currentColorMode() != colorModeMQTT {
			goto mqttAck
		}
		if ledCmd.HasBrightness {
			setLEDBrightness(ledCmd.Brightness)
		}
		if ledCmd.HasColor {
			dur := mqttBackgroundFadeDuration
			if ledCmd.HasTransition {
				dur = ledCmd.Transition
			}
			setBackgroundColorTransition(ledCmd.Color, dur)
		}
	}

mqttAck:
	// MQTT 5.0 Request/Response: send a zero-allocation JSON ack if requested.
	if len(msg.ResponseTopic) > 0 {
		ack := mqttCommandAck{
			OK:         handled,
			Color:      rgbHexColor{Color: currentLEDColor(), Set: true},
			Brightness: currentLEDBrightness(),
			ActivePWM:  activePWMChannelCount(),
		}
		if payload, err := json.MarshalAppend(mqttAckBuf[:0], &ack); err == nil {
			_, _ = mqttClient.Publish(context.Background(), mqtt.Publish{
				Topic:             string(msg.ResponseTopic),
				Payload:           payload,
				QoS:               mqtt.QoS0,
				PayloadFormatUTF8: true,
				HasPayloadFormat:  true,
				ContentType:       mqttContentTypeJSON,
				CorrelationData:   msg.CorrelationData,
			})
		}
	}
}

func buildDeviceTelemetry(serialHex string, seq uint32) ([]byte, error) {
	var rssi int32
	if v, err := WifiHost.RSSI(context.Background()); err == nil {
		rssi = v
	}
	telem := mqttTelemetryMessage{
		Device:     serialHex,
		Seq:        seq,
		UptimeMs:   TIM2.Tick() / 1000,
		Unix:       time.Now().Unix(),
		RSSI:       rssi,
		Color:      rgbHexColor{Color: currentLEDColor(), Set: true},
		Brightness: currentLEDBrightness(),
		ActivePWM:  activePWMChannelCount(),
		RxMessages: atomic.LoadUint32(&mqttRxCount),
	}
	return json.MarshalAppend(mqttTelemetryBuf[:0], &telem)
}

func publishDeviceTelemetry(ctx context.Context, telemetryTopic string, seq uint32, serialHex string, aliasReady *bool) error {
	payload, err := buildDeviceTelemetry(serialHex, seq)
	if err != nil {
		return err
	}

	topic := ""
	if !*aliasReady {
		topic = telemetryTopic
	}
	_, err = mqttClient.Publish(ctx, mqtt.Publish{
		Topic:             topic,
		TopicAlias:        mqttTelemetryAlias,
		Payload:           payload,
		QoS:               mqtt.QoS0,
		PayloadFormatUTF8: true,
		HasPayloadFormat:  true,
		ContentType:       mqttContentTypeJSON,
	})
	if err == mqtt.ErrTopicAliasInvalid {
		_, err = mqttClient.Publish(ctx, mqtt.Publish{
			Topic:             telemetryTopic,
			Payload:           payload,
			QoS:               mqtt.QoS0,
			PayloadFormatUTF8: true,
			HasPayloadFormat:  true,
			ContentType:       mqttContentTypeJSON,
		})
	} else if err == nil {
		*aliasReady = true
	}
	if err == nil {
		atomic.AddUint32(&mqttTxTelemetryCount, 1)
	}
	return err
}

func stateRunMQTT(ctx context.Context) error {
	warmupMQTTJSONCodecs()

	dev, err := openSecureElement()
	if err != nil {
		return fmt.Errorf("ATECC608A open: %w", err)
	}

	serial := dev.SerialNumber()
	serialHex := provision.Hex(serial[:])

	pub, err := dev.PublicKey(mqttJWTSlot)
	if err != nil {
		return fmt.Errorf("ATECC608A slot %d public key: %w", mqttJWTSlot, err)
	}
	fmt.Printf("MQTT JWT signer: ATECC608A SN=%s slot=%d\n", serialHex, mqttJWTSlot)
	fmt.Printf("ATECC_DEVICE %s\n", serialHex)
	fmt.Printf("ATECC_PUBLIC_KEY %d %s\n", mqttJWTSlot, provision.Hex(pub[:]))

	statusTopic := "devices/" + serialHex + "/status"
	telemetryTopic := "devices/" + serialHex + "/telemetry"
	pwmTopic := "devices/" + serialHex + "/pwm"

	offlineStatus := mqttStatusMessage{Device: serialHex, Online: false}
	willPayload, _ := json.MarshalAppend(mqttWillBuf[:0], &offlineStatus)

	mqttClient.Init(nil, mqtt.NoopStorage{}, mqtt.Config{
		RxBuffer:     mqttRxBuf[:],
		TxBuffer:     mqttTxBuf[:],
		ReadTimeout:  5 * time.Second,
		WriteTimeout: 5 * time.Second,
		PollTimeout:  50 * time.Millisecond,
		OnMessage:    onMQTTMessage,
	})

	dialer := net.Dialer{Timeout: 10 * time.Second}
	var telemetrySeq uint32

	for {
		if err := ctx.Err(); err != nil {
			return err
		}

		tokenBytes, err := signDeviceJWT(dev, serialHex)
		if err != nil {
			fmt.Printf("JWT sign failed: %v\n", err)
			time.Sleep(3 * time.Second)
			continue
		}
		fmt.Printf("Signed ES256 JWT (%d bytes) via ATECC608A slot %d\n", len(tokenBytes), mqttJWTSlot)

		fmt.Printf("Connecting to MQTT broker %d.%d.%d.%d:%d...\n",
			mqttBrokerAddr.IP[0], mqttBrokerAddr.IP[1], mqttBrokerAddr.IP[2], mqttBrokerAddr.IP[3], mqttBrokerAddr.Port)
		tcpConn, err := dialer.DialTCP("tcp4", nil, &mqttBrokerAddr)
		if err != nil {
			fmt.Printf("MQTT TCP dial failed: %v (retrying in 3s)\n", err)
			time.Sleep(3 * time.Second)
			continue
		}

		if err := mqttClient.SetConn(tcpConn); err != nil {
			_ = tcpConn.Close()
			time.Sleep(time.Second)
			continue
		}

		err = mqttClient.Connect(ctx, &mqtt.Connect{
			Version:           mqtt.MQTT5,
			ClientID:          serialHex,
			Username:          serialHex,
			Password:          tokenBytes,
			CleanStart:        true,
			KeepAlive:         30,
			TopicAliasMaximum: 4,
			WillFlag:          true,
			WillQoS:           mqtt.QoS0,
			WillRetain:        true,
			WillDelayInterval: 10,
			WillTopic:         statusTopic,
			WillPayload:       willPayload,
		})
		if err != nil {
			fmt.Printf("MQTT CONNECT failed: %v (retrying in 3s)\n", err)
			_ = tcpConn.Close()
			time.Sleep(3 * time.Second)
			continue
		}
		fmt.Printf("MQTT connected as %s\n", serialHex)

		pollErrCh := make(chan error, 1)
		go func() {
			for {
				if perr := mqttClient.PollTimeout(50 * time.Millisecond); perr != nil {
					pollErrCh <- perr
					return
				}
			}
		}()

		if _, err := mqttClient.SubscribeTopic(ctx, mqttLEDTopic, mqtt.QoS0, nil); err != nil {
			fmt.Printf("MQTT subscribe %q failed: %v\n", mqttLEDTopic, err)
			_ = mqttClient.Disconnect(ctx, false)
			<-pollErrCh
			time.Sleep(3 * time.Second)
			continue
		}
		_, _ = mqttClient.SubscribeTopic(ctx, pwmTopic, mqtt.QoS0, nil)

		// Publish retained JSON birth status on devices/<serial>/status.
		onlineStatus := mqttStatusMessage{
			Device: serialHex,
			Online: true,
			Unix:   time.Now().Unix(),
		}
		if statusJSON, err := json.MarshalAppend(mqttStatusBuf[:0], &onlineStatus); err == nil {
			_, _ = mqttClient.Publish(ctx, mqtt.Publish{
				Topic:             statusTopic,
				Payload:           statusJSON,
				QoS:               mqtt.QoS0,
				Retain:            true,
				PayloadFormatUTF8: true,
				HasPayloadFormat:  true,
				ContentType:       mqttContentTypeJSON,
			})
		}

		fmt.Printf("Subscribed to %q and %q; publishing JSON telemetry to %q\n",
			mqttLEDTopic, pwmTopic, telemetryTopic)

		aliasReady := false
		telemetrySeq++
		if err := publishDeviceTelemetry(ctx, telemetryTopic, telemetrySeq, serialHex, &aliasReady); err != nil {
			fmt.Printf("MQTT telemetry publish error: %v\n", err)
		}

		ticker := time.NewTicker(mqttTelemetryInterval)
		sessionOpen := true
		for sessionOpen {
			select {
			case <-ctx.Done():
				ticker.Stop()
				_ = mqttClient.Disconnect(context.Background(), false)
				return ctx.Err()
			case perr := <-pollErrCh:
				ticker.Stop()
				fmt.Printf("MQTT disconnected: %v (reconnecting in 2s)\n", perr)
				_ = tcpConn.Close()
				sessionOpen = false
			case <-ticker.C:
				telemetrySeq++
				if err := publishDeviceTelemetry(ctx, telemetryTopic, telemetrySeq, serialHex, &aliasReady); err != nil {
					fmt.Printf("MQTT telemetry publish error: %v\n", err)
				}
			}
		}

		time.Sleep(2 * time.Second)
	}
}
