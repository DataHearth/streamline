package oauth

import (
	"net/url"

	"github.com/datahearth/streamline/internal/config"
)

// resourcePath is where the one resource tokens are issued for is served.
const resourcePath = "/mcp"

// Issuer returns the public URL without its trailing slash, the one name the
// server goes by in its metadata, its redirects and the resource it protects.
// It is false when OAuth is off: mcp.enabled is, or the public URL is not an
// https one naming a host and nothing else.
func Issuer() (string, bool) {
	if !config.Get().MCP.Enabled {
		return "", false
	}
	u, err := url.Parse(config.PublicURL())
	if err != nil || u.Scheme != "https" || u.Host == "" ||
		(u.Path != "" && u.Path != "/") ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	return "https://" + u.Host, true
}
