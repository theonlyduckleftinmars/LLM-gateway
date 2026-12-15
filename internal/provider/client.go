package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"time"
)

// NewClient returns a client that never follows redirects and ignores proxy settings.
// It has no timeout of its own: the caller's context sets the deadline.
func NewClient() *http.Client {
	return &http.Client{
		Transport:     &http.Transport{Proxy: nil, IdleConnTimeout: 90 * time.Second, TLSHandshakeTimeout: 5 * time.Second},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// post sends a JSON body and returns the 200 response body (at most MaxResponseBytes).
// Every failure is an *Error; no provider text is kept.
func post(ctx context.Context, c *http.Client, url string, headers map[string]string, body any) ([]byte, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, &Error{ClientError, 0}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return nil, &Error{ClientError, 0}
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		var ne net.Error
		if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
			return nil, &Error{Timeout, 0}
		}
		return nil, &Error{ServerError, 0}
	}
	defer resp.Body.Close()
	if code := statusCode(resp.StatusCode); code != "" {
		return nil, &Error{code, resp.StatusCode}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes+1))
	if err != nil {
		var ne net.Error
		if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
			return nil, &Error{Timeout, resp.StatusCode}
		}
		return nil, &Error{ServerError, resp.StatusCode}
	}
	if len(raw) > MaxResponseBytes {
		return nil, &Error{BadResponse, resp.StatusCode}
	}
	return raw, nil
}

// statusCode maps a non-200 status to a code; "" means 200.
func statusCode(s int) Code {
	switch {
	case s == http.StatusOK:
		return ""
	case s == http.StatusTooManyRequests:
		return RateLimited
	case s == http.StatusUnauthorized || s == http.StatusForbidden:
		return Auth
	case s >= 500:
		return ServerError
	case s >= 400:
		return ClientError
	}
	return BadResponse // 1xx, 2xx other than 200, 3xx (never followed)
}
