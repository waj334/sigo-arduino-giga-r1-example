package main

import (
	"net"
	"time"
)

var (
	// mqttBrokerAddr is the IPv4 address and TCP port of the custom CoMQTT
	// broker running on the LAN with ATECC608A ES256 JWT authentication.
	mqttBrokerAddr = net.TCPAddr{
		IP:   [4]byte{192, 168, 0, 168},
		Port: 1883,
	}
)

const (
	// mqttLEDTopic is the MQTT topic subscribed to for LED color commands.
	mqttLEDTopic = "led/color"

	// mqttTelemetryInterval is how often JSON device telemetry is published to
	// devices/<serial>/telemetry while connected.
	mqttTelemetryInterval = 5 * time.Second

	// mqttTelemetryAlias is the MQTT 5.0 TopicAlias used for telemetry publishes.
	mqttTelemetryAlias uint16 = 1

	// mqttJWTAudience is the JWT "aud" claim expected by the CoMQTT broker.
	mqttJWTAudience = "comqtt"

	// mqttJWTSlot is the ATECC608A P-256 private key slot used to sign JWTs.
	mqttJWTSlot uint16 = 0

	// mqttJWTLifetimeSec is how long each signed MQTT CONNECT JWT remains valid.
	mqttJWTLifetimeSec = 3600
)
