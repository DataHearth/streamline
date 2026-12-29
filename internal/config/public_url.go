package config

import (
	"os"
	"strconv"
)

// PublicURL returns the public base URL. Invite links, the auth cookies'
// Secure flag, the cross-site and DNS-rebinding checks and the system page
// read it; an OIDC redirect URI uses the origin its request arrived on.
// Priority: STREAMLINE_PUBLIC_URL env var
// (not part of the config schema — read directly) then http://host:port from
// the config. Should be overridden to an https URL when running behind a
// reverse proxy.
func PublicURL() string {
	if u := ConfiguredPublicURL(); u != "" {
		return u
	}
	c := Get()
	return "http://" + c.Server.Host + ":" + strconv.Itoa(int(c.Server.Port))
}

// ConfiguredPublicURL returns the public base URL only when the operator set
// one: PublicURL's fallback is the listen address, often 0.0.0.0, which is no
// use to someone who has to type it elsewhere.
func ConfiguredPublicURL() string {
	return os.Getenv("STREAMLINE_PUBLIC_URL")
}
