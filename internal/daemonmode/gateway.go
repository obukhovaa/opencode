package daemonmode

import (
	"net/url"
	"os"
	"strings"
)

// ValidGateway pins both routing and authentication to process settings.
// An absent workspace value must never fall back to the public provider.
func ValidGateway(baseURL, key string, headers map[string]string) bool {
	if baseURL != os.Getenv("LOCAL_ENDPOINT") || key != os.Getenv("LOCAL_ENDPOINT_API_KEY") ||
		strings.TrimSpace(key) == "" || len(headers) != 0 {
		return false
	}
	u, err := url.Parse(baseURL)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" &&
		u.User == nil && (u.Path == "" || u.Path == "/") && u.RawPath == "" && !strings.ContainsAny(baseURL, "?#")
}
