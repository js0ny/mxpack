package matrix

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/js0ny/mxpack/internal/logging"
)

// StateEvent represents a Matrix room state event returned by /rooms/{roomId}/state.
type StateEvent struct {
	Type     string          `json:"type"`
	StateKey string          `json:"state_key"`
	Content  json.RawMessage `json:"content"`
	EventID  string          `json:"event_id,omitempty"`
}

// APIError represents an error response returned by a Matrix homeserver.
type APIError struct {
	StatusCode   int
	ErrCode      string `json:"errcode"`
	ErrMessage   string `json:"error"`
	RetryAfterMS int64  `json:"retry_after_ms"`
}

func (e *APIError) Error() string {
	if e.ErrCode != "" {
		return fmt.Sprintf("matrix API error %d (%s): %s", e.StatusCode, e.ErrCode, e.ErrMessage)
	}
	return fmt.Sprintf("matrix API error %d: %s", e.StatusCode, e.ErrMessage)
}

// Client is a minimal, pure-Go Matrix Client-Server API client.
type Client struct {
	Homeserver string
	Token      string
	HTTPClient *http.Client
	Logger     *logging.Logger
	MaxRetries int
	Sleep      func(ctx context.Context, d time.Duration) error
}

// NewClient constructs a Client for a Matrix homeserver.
func NewClient(homeserver, token string, logger *logging.Logger) *Client {
	return &Client{
		Homeserver: strings.TrimRight(strings.TrimSpace(homeserver), "/"),
		Token:      token,
		HTTPClient: &http.Client{Timeout: 60 * time.Second},
		Logger:     logger,
		MaxRetries: 4,
		Sleep:      defaultSleep,
	}
}

func defaultSleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// ParseMXC splits an mxc://<server>/<media_id> URI into its server name and media ID.
func ParseMXC(mxc string) (string, string, error) {
	if !strings.HasPrefix(mxc, "mxc://") {
		return "", "", fmt.Errorf("invalid mxc URI %q: missing mxc:// prefix", mxc)
	}
	rest := strings.TrimPrefix(mxc, "mxc://")
	server, mediaID, ok := strings.Cut(rest, "/")
	if !ok || server == "" || mediaID == "" || strings.Contains(mediaID, "/") {
		return "", "", fmt.Errorf("invalid mxc URI %q", mxc)
	}
	return server, mediaID, nil
}

// WhoAmI verifies the access token and returns the authenticated Matrix user ID.
func (c *Client) WhoAmI(ctx context.Context) (string, error) {
	endpoint := c.Homeserver + "/_matrix/client/v3/account/whoami"
	body, _, err := c.do(ctx, http.MethodGet, endpoint, "", nil)
	if err != nil {
		return "", err
	}
	var resp struct {
		UserID string `json:"user_id"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return "", fmt.Errorf("decode whoami response: %w", err)
	}
	return resp.UserID, nil
}

// GetRoomState returns all current state events in roomID.
func (c *Client) GetRoomState(ctx context.Context, roomID string) ([]StateEvent, error) {
	endpoint := fmt.Sprintf("%s/_matrix/client/v3/rooms/%s/state",
		c.Homeserver, url.PathEscape(roomID))
	body, _, err := c.do(ctx, http.MethodGet, endpoint, "", nil)
	if err != nil {
		return nil, err
	}
	var events []StateEvent
	if err := json.Unmarshal(body, &events); err != nil {
		return nil, fmt.Errorf("decode room state response: %w", err)
	}
	return events, nil
}

// PutRoomState writes a state event to roomID and returns the resulting event_id.
func (c *Client) PutRoomState(ctx context.Context, roomID, eventType, stateKey string, content any) (string, error) {
	payload, err := json.Marshal(content)
	if err != nil {
		return "", fmt.Errorf("marshal state event content: %w", err)
	}
	endpoint := fmt.Sprintf("%s/_matrix/client/v3/rooms/%s/state/%s/%s",
		c.Homeserver,
		url.PathEscape(roomID),
		url.PathEscape(eventType),
		url.PathEscape(stateKey),
	)
	body, _, err := c.do(ctx, http.MethodPut, endpoint, "application/json", payload)
	if err != nil {
		return "", err
	}
	var resp struct {
		EventID string `json:"event_id"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return "", fmt.Errorf("decode put state response: %w", err)
	}
	return resp.EventID, nil
}

// UploadMedia uploads raw bytes to the Matrix content repository and returns its mxc:// URI.
func (c *Client) UploadMedia(ctx context.Context, filename, contentType string, data []byte) (string, error) {
	q := url.Values{}
	if filename != "" {
		q.Set("filename", filename)
	}
	endpoint := c.Homeserver + "/_matrix/media/v3/upload"
	if enc := q.Encode(); enc != "" {
		endpoint += "?" + enc
	}
	if contentType == "" {
		contentType = "application/octet-stream"
	}

	body, _, err := c.do(ctx, http.MethodPost, endpoint, contentType, data)
	if err != nil {
		return "", err
	}
	var resp struct {
		ContentURI string `json:"content_uri"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return "", fmt.Errorf("decode upload response: %w", err)
	}
	if resp.ContentURI == "" {
		return "", errors.New("upload response missing content_uri")
	}
	return resp.ContentURI, nil
}

// DownloadMedia downloads an mxc:// URI, trying the Matrix v1.11+ authenticated
// endpoint first and falling back to the legacy v3 download endpoint on 404.
func (c *Client) DownloadMedia(ctx context.Context, mxcURL string) ([]byte, string, error) {
	server, mediaID, err := ParseMXC(mxcURL)
	if err != nil {
		return nil, "", err
	}

	v1Endpoint := fmt.Sprintf("%s/_matrix/client/v1/media/download/%s/%s",
		c.Homeserver, url.PathEscape(server), url.PathEscape(mediaID))
	data, ct, err := c.do(ctx, http.MethodGet, v1Endpoint, "", nil)
	if err == nil {
		return data, ct, nil
	}

	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
		c.logDebug("v1 authenticated media endpoint returned 404 for %s; falling back to v3", mxcURL)
		v3Endpoint := fmt.Sprintf("%s/_matrix/media/v3/download/%s/%s",
			c.Homeserver, url.PathEscape(server), url.PathEscape(mediaID))
		return c.do(ctx, http.MethodGet, v3Endpoint, "", nil)
	}
	return nil, "", err
}

func (c *Client) do(ctx context.Context, method, endpoint, contentType string, payload []byte) ([]byte, string, error) {
	httpClient := c.HTTPClient
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	sleepFn := c.Sleep
	if sleepFn == nil {
		sleepFn = defaultSleep
	}
	maxRetries := c.MaxRetries
	if maxRetries < 0 {
		maxRetries = 0
	}

	for attempt := 0; ; attempt++ {
		var bodyReader io.Reader
		if payload != nil {
			bodyReader = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, endpoint, bodyReader)
		if err != nil {
			return nil, "", fmt.Errorf("create request %s %s: %w", method, endpoint, err)
		}
		if c.Token != "" {
			req.Header.Set("Authorization", "Bearer "+c.Token)
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		req.Header.Set("User-Agent", "mxpack")

		c.logDebug("%s %s (attempt %d)", method, endpoint, attempt+1)

		resp, err := httpClient.Do(req)
		if err != nil {
			if attempt < maxRetries && ctx.Err() == nil {
				wait := time.Duration(1<<attempt) * 500 * time.Millisecond
				c.logWarn("request %s %s failed (%v); retrying in %s", method, endpoint, err, wait)
				if serr := sleepFn(ctx, wait); serr != nil {
					return nil, "", serr
				}
				continue
			}
			return nil, "", fmt.Errorf("request %s %s: %w", method, endpoint, err)
		}

		respBody, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, "", fmt.Errorf("read response %s %s: %w", method, endpoint, readErr)
		}

		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return respBody, resp.Header.Get("Content-Type"), nil
		}

		apiErr := parseAPIError(resp.StatusCode, respBody)
		if shouldRetry(resp.StatusCode) && attempt < maxRetries {
			wait := retryDelay(apiErr, resp.Header.Get("Retry-After"), attempt)
			c.logWarn("received HTTP %d on %s %s; retrying in %s", resp.StatusCode, method, endpoint, wait)
			if serr := sleepFn(ctx, wait); serr != nil {
				return nil, "", serr
			}
			continue
		}

		return nil, "", apiErr
	}
}

func parseAPIError(status int, body []byte) *APIError {
	apiErr := &APIError{StatusCode: status}
	if err := json.Unmarshal(body, apiErr); err != nil || (apiErr.ErrCode == "" && apiErr.ErrMessage == "") {
		msg := strings.TrimSpace(string(body))
		if len(msg) > 256 {
			msg = msg[:256]
		}
		apiErr.ErrMessage = msg
	}
	return apiErr
}

func shouldRetry(status int) bool {
	return status == http.StatusTooManyRequests ||
		status == http.StatusBadGateway ||
		status == http.StatusServiceUnavailable ||
		status == http.StatusGatewayTimeout
}

func retryDelay(apiErr *APIError, retryAfterHeader string, attempt int) time.Duration {
	if apiErr != nil && apiErr.RetryAfterMS > 0 {
		return time.Duration(apiErr.RetryAfterMS) * time.Millisecond
	}
	if retryAfterHeader != "" {
		if secs, err := strconv.Atoi(strings.TrimSpace(retryAfterHeader)); err == nil && secs > 0 {
			return time.Duration(secs) * time.Second
		}
	}
	return time.Duration(1<<attempt) * time.Second
}

func (c *Client) logDebug(format string, args ...any) {
	if c.Logger != nil {
		c.Logger.Debug("matrix.client", format, args...)
	}
}

func (c *Client) logWarn(format string, args ...any) {
	if c.Logger != nil {
		c.Logger.Warn("matrix.client", format, args...)
	}
}
