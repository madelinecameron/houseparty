package secrets

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"time"
)

// renderEnvVar fetches a single environment variable from a Render service via
// the public API. Kept minimal (stdlib only) and self-contained to avoid an
// import cycle with the providers package.
func renderEnvVar(serviceID, key string) (string, error) {
	token := os.Getenv("RENDER_API_KEY")
	if token == "" {
		return "", fmt.Errorf("RENDER_API_KEY not set; needed to resolve render-env://%s/%s", serviceID, key)
	}
	url := fmt.Sprintf("https://api.render.com/v1/services/%s/env-vars?limit=100", serviceID)
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")

	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("render api %s: %s", url, resp.Status)
	}
	var items []struct {
		EnvVar struct {
			Key   string `json:"key"`
			Value string `json:"value"`
		} `json:"envVar"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&items); err != nil {
		return "", err
	}
	for _, it := range items {
		if it.EnvVar.Key == key {
			return it.EnvVar.Value, nil
		}
	}
	return "", fmt.Errorf("env var %q not found on render service %s", key, serviceID)
}
