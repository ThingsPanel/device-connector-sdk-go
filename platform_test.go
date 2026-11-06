package connectorsdk

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const goodToken = "pri_0123456789abcdef.0123456789abcdef0123456789abcdef0123456789abcdef"

func platformStub(t *testing.T, status int, body string, calls *int32, lastAuth *atomic.Value) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(calls, 1)
		if lastAuth != nil {
			lastAuth.Store(r.Header.Get("Authorization") + "|" + r.URL.Path)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
}

func TestPlatformClientSendsBearerOnAllFiveEntrypoints(t *testing.T) {
	var calls int32
	var auth atomic.Value
	srv := platformStub(t, 200, `{"code":200,"data":{"ok":true}}`, &calls, &auth)
	defer srv.Close()
	c := NewPlatformClient(ConnectorInfo{BackendURL: srv.URL, ServiceIdentifier: "homeassistant", RuntimeToken: goodToken}, nil)
	ctx := context.Background()
	steps := map[string]func() error{
		"/api/v1/plugin/heartbeat":           func() error { return c.Heartbeat(ctx) },
		"/api/v1/plugin/device/config":       func() error { _, e := c.DeviceConfig(ctx, "d1", "", ""); return e },
		"/api/v1/plugin/devices":             func() error { _, e := c.Devices(ctx, "1", 1, 10); return e },
		"/api/v1/plugin/service/access/list": func() error { _, e := c.ServiceAccessList(ctx); return e },
		"/api/v1/plugin/service/access":      func() error { _, e := c.ServiceAccess(ctx, "a1"); return e },
	}
	for path, call := range steps {
		if err := call(); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if got := auth.Load().(string); got != "Bearer "+goodToken+"|"+path {
			t.Fatalf("%s: wrong auth/path %q", path, got)
		}
	}
}

func TestPlatformClientNeverCallsAnonymously(t *testing.T) {
	var calls int32
	srv := platformStub(t, 200, `{}`, &calls, nil)
	defer srv.Close()
	c := NewPlatformClient(ConnectorInfo{BackendURL: srv.URL, ServiceIdentifier: "x"}, nil)
	if _, err := c.ServiceAccessList(context.Background()); !errors.Is(err, ErrNoRuntimeIdentity) || !IsAuthFailure(err) {
		t.Fatalf("want ErrNoRuntimeIdentity, got %v", err)
	}
	if calls != 0 {
		t.Fatalf("an anonymous request reached the platform")
	}
}

func TestPlatformClientDoesNotFollowRedirects(t *testing.T) {
	var destinationCalls int32
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&destinationCalls, 1)
		w.WriteHeader(http.StatusOK)
	}))
	defer destination.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", destination.URL)
		w.WriteHeader(http.StatusFound)
	}))
	defer origin.Close()

	client := NewPlatformClient(ConnectorInfo{BackendURL: origin.URL, ServiceIdentifier: "x", RuntimeToken: goodToken}, nil)
	err := client.Heartbeat(context.Background())
	var platformErr *PlatformError
	if !errors.As(err, &platformErr) || platformErr.Status != http.StatusFound {
		t.Fatalf("expected surfaced redirect response, got %v", err)
	}
	if got := atomic.LoadInt32(&destinationCalls); got != 0 {
		t.Fatalf("followed redirect to another origin %d times", got)
	}
}

func TestPlatformErrorsAreDistinct(t *testing.T) {
	var calls int32
	srv := platformStub(t, 503, `{"code":503,"data":{"errorCode":"PLUGIN_RUNTIME_IDENTITY_REQUIRED","state":"blocked","automatic_retry":false}}`, &calls, nil)
	defer srv.Close()
	c := NewPlatformClient(ConnectorInfo{BackendURL: srv.URL, ServiceIdentifier: "x", RuntimeToken: goodToken}, nil)
	err := c.Heartbeat(context.Background())
	if !errors.Is(err, ErrIdentityRequired) || errors.Is(err, ErrScopeDenied) {
		t.Fatalf("503 must be ErrIdentityRequired, got %v", err)
	}
	srv403 := platformStub(t, 403, `{"code":403,"data":{"errorCode":"PLUGIN_RUNTIME_SCOPE_DENIED"}}`, &calls, nil)
	defer srv403.Close()
	c = NewPlatformClient(ConnectorInfo{BackendURL: srv403.URL, ServiceIdentifier: "x", RuntimeToken: goodToken}, nil)
	if err := c.Heartbeat(context.Background()); !errors.Is(err, ErrScopeDenied) || errors.Is(err, ErrIdentityRequired) {
		t.Fatalf("403 must be ErrScopeDenied, got %v", err)
	}
	// A plain 503 without the code (for example an overloaded proxy) is not an identity failure.
	srvPlain := platformStub(t, 503, `busy`, &calls, nil)
	defer srvPlain.Close()
	c = NewPlatformClient(ConnectorInfo{BackendURL: srvPlain.URL, ServiceIdentifier: "x", RuntimeToken: goodToken}, nil)
	if err := c.Heartbeat(context.Background()); IsAuthFailure(err) || err == nil {
		t.Fatalf("plain 503 must be a retryable error, got %v", err)
	}
}

func TestHeartbeatStopsAfterIdentityRejection(t *testing.T) {
	var calls int32
	srv := platformStub(t, 503, `{"data":{"errorCode":"PLUGIN_RUNTIME_IDENTITY_REQUIRED"}}`, &calls, nil)
	defer srv.Close()
	s := NewServer(ConnectorInfo{BackendURL: srv.URL, ServiceIdentifier: "x", RuntimeToken: goodToken, HeartbeatInterval: 10 * time.Millisecond}, nil)
	done := make(chan struct{})
	go func() { s.runHeartbeat(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("heartbeat kept retrying a rejected identity")
	}
	time.Sleep(60 * time.Millisecond)
	if n := atomic.LoadInt32(&calls); n != 1 {
		t.Fatalf("want exactly 1 call, got %d", n)
	}
}

func TestHeartbeatWithoutTokenSendsNothing(t *testing.T) {
	var calls int32
	srv := platformStub(t, 200, `{}`, &calls, nil)
	defer srv.Close()
	s := NewServer(ConnectorInfo{BackendURL: srv.URL, ServiceIdentifier: "x", HeartbeatInterval: 10 * time.Millisecond}, nil)
	s.runHeartbeat(context.Background())
	if calls != 0 {
		t.Fatal("heartbeat went out anonymously")
	}
}

func TestFromEnvReadsTokenAndNeverPrintsIt(t *testing.T) {
	t.Setenv("TP_PLUGIN_RUNTIME_TOKEN", goodToken)
	t.Setenv("TP_PLUGIN_SERVICE_IDENTIFIER", "homeassistant")
	t.Setenv("CONNECTOR_SERVICE_IDENTIFIER", "ignored")
	info := fromEnv()
	if info.RuntimeToken != goodToken || info.ServiceIdentifier != "homeassistant" {
		t.Fatalf("env not read: %+v", info.ServiceIdentifier)
	}
	for _, s := range []string{fmt.Sprintf("%v", info), fmt.Sprintf("%+v", info), fmt.Sprintf("%#v", info), info.String()} {
		if strings.Contains(s, "0123456789abcdef") {
			t.Fatalf("token leaked: %s", s)
		}
	}
}

func TestConnectorInfoStringRedactsEndpointCredentials(t *testing.T) {
	info := ConnectorInfo{
		BackendURL:   "https://user:backend-secret@example.test?token=query-secret",
		MQTTBroker:   "tcp://user:mqtt-secret@broker.example.test:1883",
		RuntimeToken: goodToken,
	}
	for _, rendered := range []string{fmt.Sprintf("%v", info), fmt.Sprintf("%+v", info), fmt.Sprintf("%#v", info)} {
		for _, secret := range []string{"backend-secret", "query-secret", "mqtt-secret", "0123456789abcdef"} {
			if strings.Contains(rendered, secret) {
				t.Fatalf("ConnectorInfo formatting leaked %q: %s", secret, rendered)
			}
		}
	}
}

func TestFromEnvKeepsUpstreamMQTTConfig(t *testing.T) {
	t.Setenv("TP_MQTT_BROKER", "tcp://preferred:1883")
	t.Setenv("MQTT_BROKER", "tcp://fallback:1883")
	t.Setenv("CONNECTOR_SERVICE_IDENTIFIER", "legacy-service")
	t.Setenv("TP_PLUGIN_SERVICE_IDENTIFIER", "managed-service")
	info := fromEnv()
	if info.MQTTBroker != "tcp://preferred:1883" || info.ServiceIdentifier != "managed-service" {
		t.Fatalf("upstream env compatibility lost: broker=%q service=%q", info.MQTTBroker, info.ServiceIdentifier)
	}
}

func TestFromEnvReadsTokenFile(t *testing.T) {
	path := t.TempDir() + "/token"
	if err := writeFile(path, goodToken+"\n"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TP_PLUGIN_RUNTIME_TOKEN", "")
	t.Setenv("TP_PLUGIN_RUNTIME_TOKEN_FILE", path)
	if got := fromEnv().RuntimeToken; got != goodToken {
		t.Fatalf("file token not read: %q", got)
	}
}

func writeFile(path, content string) error { return osWriteFile(path, []byte(content), 0o600) }

var osWriteFile = os.WriteFile
