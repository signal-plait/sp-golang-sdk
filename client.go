package signalplait

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/signal-plait/sp-golang-sdk/connection"
	"github.com/signal-plait/sp-golang-sdk/fileupload"
	"github.com/signal-plait/sp-golang-sdk/wovenexport"
)

// Default production endpoints used when Config leaves them blank.
const (
	DefaultAuthBase = "https://api.signalplait.com/auth"
	DefaultAPIBase  = "https://api.signalplait.com/file-upload/customer/v1"
)

// Config is the input to [New]. Only ClientID and ClientSecret are
// required; everything else has a sensible default suitable for
// production use.
type Config struct {
	ClientID     string
	ClientSecret string

	// AuthBase points at the OAuth token endpoint host. Defaults to
	// DefaultAuthBase. The SDK appends "/oauth/token" itself.
	AuthBase string

	// APIBase points at the customer-API mount. Defaults to
	// DefaultAPIBase. Per-service paths (uploads/wovens) are appended
	// by the respective sub-services.
	APIBase string

	// Scopes optionally narrows the access token to a subset of the
	// credential's allowed scopes. Empty means "every scope on the
	// credential".
	Scopes []string

	// HTTPClient is reused for both the token exchange and the
	// customer-API calls. The default sets connect (10s), TLS handshake
	// (10s) and response-header (5m) timeouts but no overall Timeout, so a
	// large download or upload is not cut off partway; bound a call with
	// its context. Pass your own to set proxies, TLS config, or an overall
	// Timeout; it is copied, its CheckRedirect is kept for API calls, and
	// the token endpoint is never followed through a redirect. AuthBase and APIBase must be https (http only for localhost).
	HTTPClient *http.Client

	// Logger receives debug-level events for token mints and retries.
	// Defaults to a no-op handler.
	Logger *slog.Logger

	// UserAgent overrides the SDK's User-Agent string.
	UserAgent string

	// Retry tunes the SDK's 5xx/429/network retry policy. Zero values
	// are replaced with defaults (3 attempts, 200ms initial backoff,
	// 5s cap, 2x multiplier, 50% jitter, Retry-After honoured up to 30s).
	Retry connection.RetryConfig
}

// Client groups the auth-aware Connection and the per-capability
// sub-services. Construct one with [New] and call methods on
// FileUpload / WovenExport.
type Client struct {
	Connection  connection.Connection
	FileUpload  fileupload.Service
	WovenExport wovenexport.Service
}

// New wires a Client from cfg. The constructor does not perform any
// network I/O; the first token exchange happens lazily on the first
// service call.
func New(cfg Config) (*Client, error) {
	if cfg.ClientID == "" {
		return nil, errors.New("signalplait: Config.ClientID is required")
	}
	if cfg.ClientSecret == "" {
		return nil, errors.New("signalplait: Config.ClientSecret is required")
	}
	if cfg.AuthBase == "" {
		cfg.AuthBase = DefaultAuthBase
	}
	if cfg.APIBase == "" {
		cfg.APIBase = DefaultAPIBase
	}
	if cfg.UserAgent == "" {
		cfg.UserAgent = fmt.Sprintf("sp-golang-sdk/%s", Version)
	}

	conn, err := connection.New(connection.Config{
		ClientID:     cfg.ClientID,
		ClientSecret: cfg.ClientSecret,
		AuthBase:     strings.TrimRight(cfg.AuthBase, "/"),
		Scopes:       cfg.Scopes,
		HTTPClient:   cfg.HTTPClient,
		Logger:       cfg.Logger,
		UserAgent:    cfg.UserAgent,
		Retry:        cfg.Retry,
	})
	if err != nil {
		return nil, err
	}

	apiBase := strings.TrimRight(cfg.APIBase, "/")
	if err := connection.ValidateBaseURL("APIBase", apiBase); err != nil {
		return nil, err
	}
	return &Client{
		Connection:  conn,
		FileUpload:  fileupload.New(conn, apiBase),
		WovenExport: wovenexport.New(conn, apiBase),
	}, nil
}

// Close releases any resources held by the underlying Connection.
// Calling Close more than once is safe.
func (c *Client) Close() error {
	if c == nil || c.Connection == nil {
		return nil
	}
	return c.Connection.Close()
}

// String and GoString redact the secret, so a Config printed with %v, %+v or
// %#v (a log line, a panic) never carries it.
func (c Config) String() string {
	secret := ""
	if c.ClientSecret != "" {
		secret = "[redacted]"
	}
	return fmt.Sprintf("signalplait.Config{ClientID:%q ClientSecret:%q AuthBase:%q APIBase:%q}", c.ClientID, secret, c.AuthBase, c.APIBase)
}

// GoString is String, for %#v.
func (c Config) GoString() string { return c.String() }

// LogValue redacts the secret for slog, which would otherwise print the struct.
func (c Config) LogValue() slog.Value {
	secret := ""
	if c.ClientSecret != "" {
		secret = "[redacted]"
	}
	return slog.GroupValue(slog.String("ClientID", c.ClientID), slog.String("ClientSecret", secret), slog.String("AuthBase", c.AuthBase), slog.String("APIBase", c.APIBase))
}

// MarshalJSON redacts the secret, so a Config encoded to JSON carries none. It
// also leaves out the scopes, retry policy, HTTP client, logger and user agent:
// the JSON is for a log line, and cannot be read back as a working Config.
func (c Config) MarshalJSON() ([]byte, error) {
	secret := ""
	if c.ClientSecret != "" {
		secret = "[redacted]"
	}
	return json.Marshal(struct{ ClientID, ClientSecret, AuthBase, APIBase string }{c.ClientID, secret, c.AuthBase, c.APIBase})
}
