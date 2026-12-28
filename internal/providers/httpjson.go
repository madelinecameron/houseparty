package providers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

var httpClient = &http.Client{Timeout: 20 * time.Second}

// getJSON performs an authenticated GET and decodes the body into out. The
// auth header is provided by the caller (Bearer or otherwise).
func getJSON(url, authHeader, authValue string, out any) error {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return err
	}
	req.Header.Set(authHeader, authValue)
	req.Header.Set("Accept", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if !ok2xx(resp.StatusCode) {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("GET %s: %s: %s", url, resp.Status, string(body))
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// postJSON performs an authenticated POST of a JSON payload. It decodes the
// response into out on any status — provider APIs report creation failures in
// the body — and returns the status code so the caller can surface its own
// error field. A non-2xx status is not itself an error here.
func postJSON(url, authHeader, authValue string, payload, out any) (int, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequest("POST", url, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set(authHeader, authValue)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil && ok2xx(resp.StatusCode) {
		return resp.StatusCode, fmt.Errorf("POST %s: decode response: %w", url, err)
	}
	return resp.StatusCode, nil
}

func ok2xx(code int) bool { return code >= 200 && code < 300 }
