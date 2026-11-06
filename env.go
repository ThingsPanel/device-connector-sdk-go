package connectorsdk

import (
	"os"
	"strings"
	"time"
)

// fromEnv reads ConnectorInfo from well-known environment variables injected
// by the K8S runner's ConfigMap.
//
// Variable mapping:
//
//	TP_PLUGIN_SERVICE_IDENTIFIER (preferred) or CONNECTOR_SERVICE_IDENTIFIER → ConnectorInfo.ServiceIdentifier
//	TP_PLUGIN_RUNTIME_TOKEN or TP_PLUGIN_RUNTIME_TOKEN_FILE → ConnectorInfo.RuntimeToken
//	CONNECTOR_INSTANCE_ID        → ConnectorInfo.InstanceID
//	CONNECTOR_LISTEN_ADDR        → ConnectorInfo.ListenAddr    (default ":9001")
//	THINGSPANEL_BACKEND_URL      → ConnectorInfo.BackendURL
//	CONNECTOR_HEARTBEAT_INTERVAL → ConnectorInfo.HeartbeatInterval (default 30s)
func fromEnv() ConnectorInfo {
	interval := 30 * time.Second
	if raw := os.Getenv("CONNECTOR_HEARTBEAT_INTERVAL"); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil {
			interval = d
		}
	}

	listenAddr := os.Getenv("CONNECTOR_LISTEN_ADDR")
	if listenAddr == "" {
		listenAddr = ":9001"
	}

	serviceIdentifier := os.Getenv("TP_PLUGIN_SERVICE_IDENTIFIER")
	if serviceIdentifier == "" {
		serviceIdentifier = os.Getenv("CONNECTOR_SERVICE_IDENTIFIER")
	}
	mqttBroker := os.Getenv("TP_MQTT_BROKER")
	if mqttBroker == "" {
		mqttBroker = os.Getenv("MQTT_BROKER")
	}

	return ConnectorInfo{
		ServiceIdentifier: serviceIdentifier,
		InstanceID:        os.Getenv("CONNECTOR_INSTANCE_ID"),
		ListenAddr:        listenAddr,
		BackendURL:        os.Getenv("THINGSPANEL_BACKEND_URL"),
		HeartbeatInterval: interval,
		MQTTBroker:        mqttBroker,
		RuntimeToken:      runtimeToken(),
	}
}

// runtimeToken reads the identity injected by the installer/Agent directly or from its read-only token file.
func runtimeToken() string {
	if token := strings.TrimSpace(os.Getenv("TP_PLUGIN_RUNTIME_TOKEN")); token != "" {
		return token
	}
	if path := strings.TrimSpace(os.Getenv("TP_PLUGIN_RUNTIME_TOKEN_FILE")); path != "" {
		if raw, err := os.ReadFile(path); err == nil {
			return strings.TrimSpace(string(raw))
		}
	}
	return ""
}
