package connectorsdk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	// CodeIdentityRequired is returned when a managed runtime identity is absent, expired, revoked, or superseded.
	CodeIdentityRequired = "PLUGIN_RUNTIME_IDENTITY_REQUIRED"
	// CodeScopeDenied is returned when a valid identity requests another tenant or service's resources.
	CodeScopeDenied = "PLUGIN_RUNTIME_SCOPE_DENIED"
)

var (
	// ErrNoRuntimeIdentity means no managed runtime token was injected. The SDK never calls the platform anonymously.
	ErrNoRuntimeIdentity = errors.New("connectorsdk: no managed runtime identity (set TP_PLUGIN_RUNTIME_TOKEN or TP_PLUGIN_RUNTIME_TOKEN_FILE)")
	// ErrIdentityRequired means the platform rejected this identity. Retrying the same token cannot succeed.
	ErrIdentityRequired = errors.New("connectorsdk: platform rejected the runtime identity (PLUGIN_RUNTIME_IDENTITY_REQUIRED)")
	// ErrScopeDenied means the identity is valid but the request is outside its tenant/service scope.
	ErrScopeDenied = errors.New("connectorsdk: request is outside the runtime identity's scope (403)")
)

// PlatformError reports a non-successful response from a ThingsPanel plugin endpoint.
// errors.Is matches ErrIdentityRequired and ErrScopeDenied.
type PlatformError struct {
	Path   string
	Status int
	Code   string
}

func (e *PlatformError) Error() string {
	return fmt.Sprintf("platform %s answered %d %s", e.Path, e.Status, e.Code)
}

func (e *PlatformError) Is(target error) bool {
	switch target {
	case ErrIdentityRequired:
		return e.Status == http.StatusServiceUnavailable && e.Code == CodeIdentityRequired
	case ErrScopeDenied:
		return e.Status == http.StatusForbidden
	default:
		return false
	}
}

// IsAuthFailure reports a permanent identity/scope error that must not be retried with the same token.
func IsAuthFailure(err error) bool {
	return errors.Is(err, ErrNoRuntimeIdentity) || errors.Is(err, ErrIdentityRequired) || errors.Is(err, ErrScopeDenied)
}

// PlatformClient calls the managed plugin endpoints with Authorization: Bearer <runtime token>.
// It makes one attempt per call; callers own retry policy and must stop on IsAuthFailure.
type PlatformClient struct {
	baseURL string
	service string
	token   string
	http    *http.Client
}

// NewPlatformClient builds a client from ConnectorInfo. Redirects are not followed so a Bearer token
// cannot be forwarded by an endpoint redirect to another host.
func NewPlatformClient(info ConnectorInfo, client *http.Client) *PlatformClient {
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	safeClient := *client
	safeClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &PlatformClient{
		baseURL: strings.TrimRight(info.BackendURL, "/"),
		service: info.ServiceIdentifier,
		token:   info.RuntimeToken,
		http:    &safeClient,
	}
}

// Post sends one authenticated request and returns the response envelope's data field.
func (c *PlatformClient) Post(ctx context.Context, path string, body any) (json.RawMessage, error) {
	if c.token == "" {
		return nil, ErrNoRuntimeIdentity
	}
	if c.baseURL == "" {
		return nil, errors.New("connectorsdk: THINGSPANEL_BACKEND_URL is not set")
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("connectorsdk: POST %s: %w", path, err)
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("connectorsdk: read platform response: %w", err)
	}
	var envelope struct {
		ErrorCode string          `json:"errorCode"`
		Data      json.RawMessage `json:"data"`
	}
	_ = json.Unmarshal(payload, &envelope)
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		code := envelope.ErrorCode
		var nested struct {
			ErrorCode string `json:"errorCode"`
		}
		if json.Unmarshal(envelope.Data, &nested) == nil && nested.ErrorCode != "" {
			code = nested.ErrorCode
		}
		return nil, &PlatformError{Path: path, Status: resp.StatusCode, Code: code}
	}
	return envelope.Data, nil
}

// Heartbeat posts the connector service identifier to /api/v1/plugin/heartbeat.
func (c *PlatformClient) Heartbeat(ctx context.Context) error {
	_, err := c.Post(ctx, "/api/v1/plugin/heartbeat", map[string]string{"service_identifier": c.service})
	return err
}

// DeviceConfig posts a device identifier, voucher, or device number to /api/v1/plugin/device/config.
func (c *PlatformClient) DeviceConfig(ctx context.Context, deviceID, voucher, deviceNumber string) (json.RawMessage, error) {
	return c.Post(ctx, "/api/v1/plugin/device/config", map[string]string{
		"device_id": deviceID, "voucher": voucher, "device_number": deviceNumber,
	})
}

// Devices lists devices for this connector service at /api/v1/plugin/devices.
func (c *PlatformClient) Devices(ctx context.Context, deviceType string, page, pageSize int) (json.RawMessage, error) {
	return c.Post(ctx, "/api/v1/plugin/devices", map[string]any{
		"service_identifier": c.service, "device_type": deviceType, "page": page, "page_size": pageSize,
	})
}

// ServiceAccessList lists access points for this connector service.
func (c *PlatformClient) ServiceAccessList(ctx context.Context) (json.RawMessage, error) {
	return c.Post(ctx, "/api/v1/plugin/service/access/list", map[string]string{"service_identifier": c.service})
}

// ServiceAccess reads one service access point by ID.
func (c *PlatformClient) ServiceAccess(ctx context.Context, serviceAccessID string) (json.RawMessage, error) {
	return c.Post(ctx, "/api/v1/plugin/service/access", map[string]string{"service_access_id": serviceAccessID})
}
