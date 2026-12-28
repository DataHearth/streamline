// Package oauth is the authorization server for the /mcp resource: it reads
// who a client is from the document its client_id points to, takes the user's
// consent, and issues the tokens an assistant calls /mcp with.
package oauth

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"

	"github.com/datahearth/streamline/internal/otelx"
)

const (
	maxDocument     = 5 << 10
	documentTimeout = 5 * time.Second
	clientCacheTTL  = 10 * time.Minute
	maxCached       = 256
	maxClientName   = 100

	authMethodNone = "none"
)

var (
	tracer = otel.Tracer("github.com/datahearth/streamline/internal/oauth")

	// ErrInvalidClient is a client_id that names no usable client: the message
	// under it says which rule it broke.
	ErrInvalidClient = errors.New("oauth: invalid client")

	errInternalAddress = errors.New("refusing to reach an internal address")

	// carrierGradeNAT is the range tailnets number their machines from, which
	// netip does not count as private.
	carrierGradeNAT = netip.MustParsePrefix("100.64.0.0/10")
)

// Client is an app as its metadata document describes it. Only ID and Host are
// verified, by the document having been read from there; Name is what the app
// calls itself.
type Client struct {
	ID, Name, Host string
	RedirectURIs   []string
}

// AllowsRedirect reports whether uri is one of the client's. A loopback one
// matches on any port, since a local app listens on whichever it was given
// (RFC 8252, section 7.3).
func (c Client) AllowsRedirect(uri string) bool {
	if slices.Contains(c.RedirectURIs, uri) {
		return true
	}
	asked, ok := loopbackWithoutPort(uri)
	return ok && slices.ContainsFunc(c.RedirectURIs, func(own string) bool {
		known, ok := loopbackWithoutPort(own)
		return ok && known == asked
	})
}

// LoopbackOnly reports whether every redirect is on the user's own machine,
// where any program can claim to be the client.
func (c Client) LoopbackOnly() bool {
	return !slices.ContainsFunc(c.RedirectURIs, func(uri string) bool {
		_, ok := loopbackWithoutPort(uri)
		return !ok
	})
}

func loopbackWithoutPort(uri string) (string, bool) {
	u, err := url.Parse(uri)
	if err != nil || !isLoopbackRedirect(u) {
		return "", false
	}
	u.Host = u.Hostname()
	return u.String(), true
}

func isLoopbackRedirect(u *url.URL) bool {
	return u.Scheme == "http" &&
		(u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1")
}

// usableRedirect refuses what a browser must not be sent to with a code: the
// web app navigates to the redirect itself, so a javascript: one would run on
// Streamline's own origin, and plain http off the machine shows the code to
// the network. The MCP authorization spec allows https and loopback only.
func usableRedirect(uri string) bool {
	u, err := url.Parse(uri)
	return err == nil && u.Host != "" && isASCII(u.Host) &&
		!strings.Contains(uri, "#") &&
		(u.Scheme == "https" || isLoopbackRedirect(u))
}

// isASCII refuses a host written in its Unicode form, which can be drawn
// exactly like another one's on the consent screen. Its punycode form passes.
func isASCII(host string) bool {
	return !strings.ContainsFunc(host, func(r rune) bool { return r > 0x7e })
}

// clientDocument is the part of a Client ID Metadata Document read here.
type clientDocument struct {
	ClientID     string   `json:"client_id"`
	ClientName   string   `json:"client_name"`
	RedirectURIs []string `json:"redirect_uris"`

	AuthMethod           string   `json:"token_endpoint_auth_method"`
	SupportedAuthMethods []string `json:"token_endpoint_auth_methods_supported"`
}

// acceptsNoAuth reports whether the client can use the token endpoint without
// authenticating. ChatGPT prefers private_key_jwt and lists none beside it, so
// the first field alone is not the answer.
func (d clientDocument) acceptsNoAuth() bool {
	return d.AuthMethod == authMethodNone ||
		slices.Contains(d.SupportedAuthMethods, authMethodNone) ||
		(d.AuthMethod == "" && len(d.SupportedAuthMethods) == 0)
}

// client checks the document read from id and returns the client it describes.
func (d clientDocument) client(id string) (Client, error) {
	u, err := parseClientID(id)
	if err != nil {
		return Client{}, err
	}
	if d.ClientID != id {
		return Client{}, invalidClient("the document names another client")
	}
	if !d.acceptsNoAuth() {
		return Client{}, invalidClient(
			"the client only authenticates in ways this server does not support",
		)
	}
	redirects := slices.DeleteFunc(
		slices.Clone(d.RedirectURIs),
		func(uri string) bool { return !usableRedirect(uri) },
	)
	if len(redirects) == 0 {
		return Client{}, invalidClient("the document lists no usable redirect")
	}
	name := []rune(d.ClientName)
	return Client{
		ID:           id,
		Name:         string(name[:min(len(name), maxClientName)]),
		Host:         u.Host,
		RedirectURIs: redirects,
	}, nil
}

func parseClientID(id string) (*url.URL, error) {
	u, err := url.Parse(id)
	switch {
	case err != nil || u.Scheme != "https" || u.Host == "":
		return nil, invalidClient("the client id is not an https URL")
	case u.User != nil || strings.Contains(id, "#"):
		return nil, invalidClient("the client id has a user or a fragment")
	case u.Path == "" || u.Path == "/":
		return nil, invalidClient("the client id has no path")
	case !isASCII(u.Host):
		return nil, invalidClient("the client id's host is not in ASCII form")
	}
	return u, nil
}

func invalidClient(reason string) error {
	return fmt.Errorf("%w: %s", ErrInvalidClient, reason)
}

type cachedClient struct {
	client    Client
	fetchedAt time.Time
}

// ClientResolver turns a client_id into the client its document describes.
type ClientResolver struct {
	http *http.Client

	mu    sync.Mutex
	cache map[string]cachedClient
}

// NewClientResolver returns a resolver fetching through httpClient's transport,
// with its own deadline and following no redirect whatever httpClient says.
func NewClientResolver(httpClient *http.Client) *ClientResolver {
	c := *httpClient
	c.Timeout = documentTimeout
	c.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &ClientResolver{http: &c, cache: make(map[string]cachedClient)}
}

// Resolve returns the client clientID names, from memory when it was read in
// the last ten minutes. Every failure is an ErrInvalidClient, a document that
// could not be fetched included.
func (r *ClientResolver) Resolve(
	ctx context.Context,
	clientID string,
) (Client, error) {
	ctx, span := tracer.Start(ctx, "oauth.resolve_client")
	defer span.End()

	if c, ok := r.cached(clientID); ok {
		return c, nil
	}
	c, err := r.fetch(ctx, clientID)
	if err != nil {
		return Client{}, otelx.RecordSpanError(span, err)
	}
	r.remember(c)
	return c, nil
}

func (r *ClientResolver) fetch(
	ctx context.Context,
	clientID string,
) (Client, error) {
	if _, err := parseClientID(clientID); err != nil {
		return Client{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, clientID, nil)
	if err != nil {
		return Client{}, fmt.Errorf("%w: %w", ErrInvalidClient, err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "streamline")
	resp, err := r.http.Do(req)
	if err != nil {
		return Client{}, fmt.Errorf(
			"%w: %w", ErrInvalidClient, otelx.RedactTransportError(err),
		)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Client{}, invalidClient(
			fmt.Sprintf("the document answered %d", resp.StatusCode),
		)
	}
	var doc clientDocument
	if err := otelx.DecodeJSON(resp.Body, maxDocument, &doc); err != nil {
		return Client{}, fmt.Errorf(
			"%w: decode the document: %w", ErrInvalidClient, err,
		)
	}
	return doc.client(clientID)
}

func (r *ClientResolver) cached(id string) (Client, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.cache[id]
	if !ok || time.Since(e.fetchedAt) >= clientCacheTTL {
		return Client{}, false
	}
	return e.client, true
}

func (r *ClientResolver) remember(c Client) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, known := r.cache[c.ID]; !known && len(r.cache) >= maxCached {
		var oldest string
		for id, e := range r.cache {
			if oldest == "" || e.fetchedAt.Before(r.cache[oldest].fetchedAt) {
				oldest = id
			}
		}
		delete(r.cache, oldest)
	}
	r.cache[c.ID] = cachedClient{client: c, fetchedAt: time.Now()}
}

// GuardedHTTPClient returns a client that connects to public addresses only.
// The check runs on the address being dialled, after name resolution, so a
// name pointing inside is refused like the address itself.
//
// It ignores HTTP_PROXY: a proxy resolves the name on its own, and the only
// address the check would then see is the proxy's.
func GuardedHTTPClient() *http.Client {
	//nolint:forcetypeassert // net/http documents DefaultTransport as *Transport
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	t.DialContext = (&net.Dialer{Control: refuseInternalDial}).DialContext
	return &http.Client{
		Transport: otelhttp.NewTransport(t),
		Timeout:   documentTimeout,
	}
}

func refuseInternalDial(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	ip := ap.Addr().Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || carrierGradeNAT.Contains(ip) {
		return fmt.Errorf("%w: %s", errInternalAddress, ip)
	}
	return nil
}
