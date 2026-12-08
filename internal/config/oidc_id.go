package config

import "regexp"

// oidcProviderIDPattern is what auth.oidc[].id may hold: it is a URL path
// segment and a stored key, so it never needs escaping or folding. name, its
// former spelling, is held to nothing, so a config written before id existed
// still loads.
var oidcProviderIDPattern = regexp.MustCompile(`^[a-z0-9_-]+$`)

// ProviderID is the provider's identifier: its id, else its name. The
// /auth/oidc/<id>/ routes, the callback URL registered at the IdP, every
// linked identity and the settings API carry it.
func (c OIDCConfig) ProviderID() string {
	if c.ID != "" {
		return c.ID
	}
	return c.Name
}

// ButtonLabel is the text of the provider's sign-in button: its label, else
// its ID.
func (c OIDCConfig) ButtonLabel() string {
	if c.Label != "" {
		return c.Label
	}
	return c.ProviderID()
}
