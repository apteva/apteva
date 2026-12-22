// Package transport owns the operator project API wire protocol.
// The standalone CLI vendors this single dependency-free SDK file via go generate.
package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Request sends one operation with an optional bearer token or authenticated HTTP transport.
func Request(ctx context.Context, httpClient *http.Client, base, token, path string, in any) ([]byte, error) {
	if path != "" && !strings.HasPrefix(path, "/") {
		return nil, fmt.Errorf("invalid project path")
	}
	method := "GET"
	var body io.Reader
	if in != nil {
		method = "POST"
		b, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}
	req, e := http.NewRequestWithContext(ctx, method, strings.TrimRight(base, "/")+"/api/projects"+path, body)
	if e != nil {
		return nil, e
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	h := httpClient
	if h == nil {
		h = &http.Client{Timeout: 60 * time.Second}
	}
	client := *h
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, e := client.Do(req)
	if e != nil {
		return nil, e
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		return nil, fmt.Errorf("system HTTP %d: %s", res.StatusCode, b)
	}
	return io.ReadAll(res.Body)
}
