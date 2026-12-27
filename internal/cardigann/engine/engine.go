// Package engine runs a converted Cardigann definition: it renders the
// definition's search requests, fetches them and turns the responses into
// releases, and resolves a release's download link the way the definition's
// download block says to — the job Prowlarr's CardigannRequestGenerator and
// CardigannParser do, ported against the converted model.
//
// The definition reaches here already rewritten for Go (internal/cardigann/
// convert); what the converter could not bake in is the engine contract in
// docs/agents/cardigann.md, and this package is where it is honoured.
package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"mime"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/htmlindex"
	"golang.org/x/text/encoding/unicode"

	"github.com/datahearth/streamline/internal/cardigann"
	"github.com/datahearth/streamline/internal/otelx"
)

var (
	// ErrStatus is a response the engine cannot read as results: an
	// unexpected status, or a redirect a search path does not follow —
	// Prowlarr's cue that a session expired.
	ErrStatus = errors.New("unexpected response")
	// ErrParse is a response that does not have the shape the definition
	// describes.
	ErrParse = errors.New("unreadable response")
)

const (
	// minRequestGap is Prowlarr's own floor between two requests to one
	// indexer; a definition's requestDelay only ever raises it.
	minRequestGap = 2 * time.Second
	// regexTimeout bounds a backtracking match against a page the tracker
	// controls.
	regexTimeout = 2 * time.Second
	// maxBody bounds one tracker response.
	maxBody = 16 << 20
	// maxRedirects is net/http's own ceiling, kept once the client's policy
	// is replaced.
	maxRedirects = 10
	// userAgent is a desktop browser's, as Jackett sends: tracker front ends
	// commonly refuse a client that names itself.
	userAgent = "Mozilla/5.0 (X11; Linux x86_64; rv:139.0) Gecko/20100101 Firefox/139.0"
)

// Options configures one indexer built from a definition.
type Options struct {
	// Name keys the per-indexer request pacing.
	Name string
	// Site overrides the definition's first link; it must be one of the
	// definition's links.
	Site string
	// Settings holds the operator's values by setting name. A setting left
	// out takes the definition's default.
	Settings map[string]string
	// Client is the HTTP client requests go through. Redirect handling and
	// the cookie jar are the engine's own, layered on a copy.
	Client *http.Client
	// Now is the clock dates are read against; nil is time.Now.
	Now func() time.Time
	// Session is what an earlier login left: the cookies to send and the
	// user agent a challenge was solved under.
	Session Session
	// Solver gets the engine past a browser challenge; nil fails the request
	// with ErrChallenge instead.
	Solver *Solver
}

// Session is the state a tracker's login leaves behind, by cookie name — what
// Prowlarr keeps per indexer and replays on every request.
type Session struct {
	Cookies   map[string]string
	UserAgent string
}

// Engine is one configured indexer.
type Engine struct {
	def  *cardigann.Definition
	site *url.URL
	// endpoints is what Endpoints answers for this indexer.
	endpoints []*url.URL
	config    map[string]string
	cats      categoryMap
	client    *http.Client
	encoding  encoding.Encoding
	pace      *pacer
	clock     func() time.Time
	ua        string
	solver    *Solver
}

// New checks a definition and the operator's settings for it.
func New(def *cardigann.Definition, o Options) (*Engine, error) {
	site, err := Site(def, o.Site)
	if err != nil {
		return nil, err
	}
	config, err := Config(def, o.Settings)
	if err != nil {
		return nil, err
	}
	config["sitelink"] = site.String()
	// A path whose host does not read fails on its own, as a connection
	// error; a request to any other host still works.
	hosts, _ := endpoints(def, site, config)

	enc, err := htmlindex.Get(def.Encoding)
	if err != nil {
		return nil, fmt.Errorf("%s: encoding %q: %w", def.ID, def.Encoding, err)
	}
	if enc == unicode.UTF8 {
		enc = nil
	}

	base := o.Client
	if base == nil {
		base = http.DefaultClient
	}
	client := *base

	gap := minRequestGap
	if d := time.Duration(def.RequestDelay * float64(time.Second)); d > gap {
		gap = d
	}
	clock := o.Now
	if clock == nil {
		clock = time.Now
	}
	e := &Engine{
		def:       def,
		site:      site,
		endpoints: hosts,
		config:    config,
		cats:      newCategoryMap(def.Caps),
		client:    &client,
		encoding:  enc,
		pace:      pacerFor(o.Name, gap),
		clock:     clock,
		ua:        o.Session.UserAgent,
		solver:    o.Solver,
	}
	e.resetCookies(o.Session.Cookies)
	return e, nil
}

// Session reports the cookies the site would be sent now and the user agent
// requests go out under, for the caller to keep until the next request.
func (e *Engine) Session() Session {
	s := Session{Cookies: map[string]string{}, UserAgent: e.ua}
	for _, c := range e.client.Jar.Cookies(e.site) {
		s.Cookies[c.Name] = c.Value
	}
	return s
}

// Adopt takes over a session another engine of the same indexer earned, so
// a login that finished while this one waited for its turn is not repeated.
func (e *Engine) Adopt(s Session) {
	e.resetCookies(s.Cookies)
	if s.UserAgent != "" {
		e.ua = s.UserAgent
	}
}

// resetCookies replaces the jar with one holding just these cookies, set on
// the site. A login starts from the definition's own cookies, never from the
// session it is replacing.
func (e *Engine) resetCookies(cookies map[string]string) {
	// cookiejar.New only fails on a PublicSuffixList it is not given.
	jar, _ := cookiejar.New(nil)
	list := make([]*http.Cookie, 0, len(cookies))
	for name, value := range cookies {
		//nolint:gosec // G124: a client-side jar entry; Secure would withhold it from an http tracker
		list = append(list, &http.Cookie{Name: name, Value: value, Path: "/"})
	}
	jar.SetCookies(e.site, list)
	e.client.Jar = jar
}

func (e *Engine) now() time.Time { return e.clock() }

// Site resolves the site a definition is reached at: the override when it is
// one of the definition's links, else the first link. It always ends in '/',
// so a relative path resolves beneath it.
func Site(def *cardigann.Definition, override string) (*url.URL, error) {
	link := def.Links[0]
	if override != "" {
		norm := strings.TrimSuffix(override, "/") + "/"
		if !slices.ContainsFunc(def.Links, func(l string) bool {
			return strings.TrimSuffix(l, "/")+"/" == norm
		}) {
			return nil, fmt.Errorf(
				"%s: site %q is not one of the definition's links %v",
				def.ID, override, def.Links,
			)
		}
		link = norm
	}
	u, err := url.Parse(strings.TrimSuffix(link, "/") + "/")
	if err != nil {
		return nil, fmt.Errorf("%s: link %q: %w", def.ID, link, err)
	}
	return u, nil
}

// Endpoints lists the hosts a definition sends requests to, by scheme and
// host: its site first, then every other its search, login and download paths
// name, whatever the search. A tracker that serves its API from a host of its
// own (an "apiurl" setting) hands out download links on that host. With an
// error come the hosts that could be worked out.
func Endpoints(
	def *cardigann.Definition,
	override string,
	settings map[string]string,
) ([]*url.URL, error) {
	site, err := Site(def, override)
	if err != nil {
		return nil, err
	}
	config, err := Config(def, settings)
	if err != nil {
		return []*url.URL{site}, err
	}
	config["sitelink"] = site.String()
	return endpoints(def, site, config)
}

func endpoints(
	def *cardigann.Definition,
	site *url.URL,
	config map[string]string,
) ([]*url.URL, error) {
	query := map[string]string{}
	for _, k := range queryFields {
		query[k] = "1"
	}
	v := &vars{
		config:      config,
		query:       query,
		result:      map[string]string{},
		keywords:    "1",
		categories:  []string{"1"},
		downloadURI: uriVars(site),
	}
	out := []*url.URL{site}
	var errs []error
	for _, p := range requestPaths(def) {
		rendered, err := renderBranches(p.text, v, p.mode)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %s: %w", def.ID, p.name, err))
			continue
		}
		for _, r := range rendered {
			if p.mode == urlEncoded {
				r = strings.ReplaceAll(r, "+", "%20")
			}
			ref, err := url.Parse(strings.TrimSpace(r))
			if err != nil {
				// A path may carry a passkey, and url.Parse quotes it whole.
				errs = append(errs, fmt.Errorf(
					"%s: %s: %w", def.ID, p.name, otelx.RedactTransportError(err),
				))
				continue
			}
			u := site.ResolveReference(ref)
			if u.Host == "" || slices.ContainsFunc(out, func(o *url.URL) bool {
				return o.Scheme == u.Scheme && strings.EqualFold(o.Host, u.Host)
			}) {
				continue
			}
			out = append(out, &url.URL{Scheme: u.Scheme, Host: u.Host, Path: "/"})
		}
	}
	return out, errors.Join(errs...)
}

// requestPath is a path a definition sends requests to, and the escaping the
// engine renders it under.
type requestPath struct {
	name string
	text string
	mode templateMode
}

func requestPaths(def *cardigann.Definition) []requestPath {
	var out []requestPath
	for i, p := range def.Search.Paths {
		out = append(out, requestPath{
			fmt.Sprintf("search path %d", i), p.Path, urlEncoded,
		})
	}
	if l := def.Login; l != nil {
		path := l.Path
		if l.Method == "oneurl" {
			one, _ := l.Inputs.Get("oneurl")
			path += string(one)
		}
		out = append(out,
			requestPath{"login path", path, plainText},
			requestPath{"login submitpath", l.SubmitPath, plainText})
	}
	if d := def.Download; d != nil && d.Before != nil {
		out = append(
			out,
			requestPath{"download before path", d.Before.Path, plainText},
		)
	}
	return out
}

// Config resolves the operator's settings against the definition's, the way
// Prowlarr's GetBaseTemplateVariables does: a checkbox reads ".True" when
// ticked and "" when not, a select its option key, text and password as
// given. An unknown setting, an option no select offers and a checkbox value
// that is not a boolean are refused.
func Config(
	def *cardigann.Definition,
	values map[string]string,
) (map[string]string, error) {
	out := map[string]string{}
	var errs []error
	for name := range values {
		if !slices.ContainsFunc(def.Settings, func(s cardigann.Setting) bool {
			return s.Name == name
		}) {
			errs = append(errs, fmt.Errorf("unknown setting %q", name))
		}
	}
	for _, s := range def.Settings {
		value, set := values[s.Name]
		if !set && s.Default != nil {
			value = string(*s.Default)
		}
		switch s.Type {
		case "text", "password":
			out[s.Name] = value
		case "checkbox":
			on := false
			if value != "" {
				b, err := strconv.ParseBool(value)
				if err != nil {
					errs = append(errs, fmt.Errorf(
						"setting %q: %q is not true or false", s.Name, value,
					))
				}
				on = b
			}
			if on {
				out[s.Name] = ".True"
			} else {
				out[s.Name] = ""
			}
		case "select":
			if !set {
				value = selectDefault(s, value)
			}
			if _, ok := s.Options.Get(value); !ok {
				keys := make([]string, len(s.Options))
				for i, o := range s.Options {
					keys[i] = o.Key
				}
				errs = append(errs, fmt.Errorf(
					"setting %q: %q is not one of %v", s.Name, value, keys,
				))
			}
			out[s.Name] = value
		default:
			// info blocks and the like carry no value.
		}
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("%s: %w", def.ID, errors.Join(errs...))
	}
	return out, nil
}

// Fit splits the operator's settings into the ones Config takes for def and
// the names of the ones it refuses, sorted: what a new version of a definition
// no longer declares, or an option it no longer offers.
func Fit(
	def *cardigann.Definition,
	values map[string]string,
) (map[string]string, []string) {
	kept := map[string]string{}
	var refused []string
	if _, err := Config(def, nil); err != nil {
		return maps.Clone(values), nil
	}
	for name, value := range values {
		if _, err := Config(def, map[string]string{name: value}); err != nil {
			refused = append(refused, name)
			continue
		}
		kept[name] = value
	}
	slices.Sort(refused)
	return kept, refused
}

// selectDefault reads a select's default as one of its option keys. Two
// upstream definitions default to a key their options do not hold ("DESC"
// beside "desc", "t" beside nt/ts/sz/i), which Prowlarr indexes as -1 and
// fails on: a case-insensitive match is taken, else the first option.
func selectDefault(s cardigann.Setting, value string) string {
	if _, ok := s.Options.Get(value); ok || len(s.Options) == 0 {
		return value
	}
	for _, o := range s.Options {
		if strings.EqualFold(o.Key, value) {
			return o.Key
		}
	}
	return s.Options[0].Key
}

// pacer spaces requests to one indexer, shared by every Engine built under
// the same name so a config reload or a parallel search does not reset it.
type pacer struct {
	mu   sync.Mutex
	gap  time.Duration
	next time.Time
}

var pacers sync.Map // name → *pacer

func pacerFor(name string, gap time.Duration) *pacer {
	p, _ := pacers.LoadOrStore(name, &pacer{})
	pc := p.(*pacer)
	pc.mu.Lock()
	pc.gap = gap
	pc.mu.Unlock()
	return pc
}

func (p *pacer) wait(ctx context.Context) error {
	p.mu.Lock()
	now := time.Now()
	at := p.next
	if at.Before(now) {
		at = now
	}
	p.next = at.Add(p.gap)
	p.mu.Unlock()
	if d := at.Sub(now); d > 0 {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
	return nil
}

// request is one HTTP request the engine sends. contentType overrides the
// form encoding of a POST body.
type request struct {
	method      string
	url         string
	form        string
	contentType string
	headers     map[string]string
	referer     string
	redirect    bool
}

type response struct {
	status   int
	location string
	header   http.Header
	raw      []byte
	body     string
	url      *url.URL
}

// do sends r, and when the answer is a browser challenge, has the solver
// get through it and sends r once more under the clearance it earned.
func (e *Engine) do(ctx context.Context, r request) (*response, error) {
	resp, err := e.send(ctx, r)
	if err != nil || !isChallenge(resp) {
		return resp, err
	}
	if err := e.solve(ctx, r); err != nil {
		return nil, err
	}
	if resp, err = e.send(ctx, r); err == nil && isChallenge(resp) {
		return nil, fmt.Errorf("%w: still challenged after solving", ErrChallenge)
	}
	return resp, err
}

func (e *Engine) send(ctx context.Context, r request) (*response, error) {
	if err := e.pace.wait(ctx); err != nil {
		return nil, err
	}
	var body io.Reader
	if r.method == http.MethodPost {
		body = strings.NewReader(r.form)
	}
	// A login by get, a passkey download link and an API-key search all
	// carry their secret in the query, and net/http quotes the whole URL in
	// the error of a request it could not build or finish — a timeout
	// included. Every caller's error is logged, recorded on a span and, for
	// a login, stored and shown, so the URL is cut down here, once.
	req, err := http.NewRequestWithContext(ctx, r.method, r.url, body)
	if err != nil {
		return nil, otelx.RedactTransportError(err)
	}
	ua := userAgent
	if e.ua != "" {
		ua = e.ua
	}
	req.Header.Set("User-Agent", ua)
	if r.method == http.MethodPost {
		ct := r.contentType
		if ct == "" {
			ct = "application/x-www-form-urlencoded"
		}
		req.Header.Set("Content-Type", ct)
	}
	for k, v := range r.headers {
		req.Header.Set(k, v)
	}
	if r.referer != "" {
		req.Header.Set("Referer", r.referer)
	}
	client := *e.client
	client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		// A magnet-only tracker answers its download link with a redirect
		// to the magnet itself, which no transport can follow.
		if !r.redirect || next.URL.Scheme == "magnet" {
			return http.ErrUseLastResponse
		}
		if len(via) >= maxRedirects {
			return fmt.Errorf("stopped after %d redirects", maxRedirects)
		}
		// net/http withholds only its own credential headers from another
		// domain, and quotes the last URL, API key included, as the Referer.
		if !e.trusts(next.URL, via[0].URL) {
			for k := range r.headers {
				if !harmlessHeaders[http.CanonicalHeaderKey(k)] {
					next.Header.Del(k)
				}
			}
			next.Header.Del("Referer")
		}
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, otelx.RedactTransportError(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, err
	}
	text, err := e.decode(raw, resp.Header.Get("Content-Type"))
	if err != nil {
		return nil, err
	}
	// Links on the page resolve against the URL asked for, not wherever a
	// redirect landed, as upstream resolves them.
	return &response{
		status:   resp.StatusCode,
		location: resp.Header.Get("Location"),
		header:   resp.Header,
		raw:      raw,
		body:     text,
		url:      req.URL,
	}, nil
}

// harmlessHeaders are the headers a definition sets that say what the client
// is or accepts, and so hold no key: a third party may refuse a request
// without them.
var harmlessHeaders = map[string]bool{
	"Accept":          true,
	"Accept-Language": true,
	"Content-Type":    true,
	"User-Agent":      true,
}

// trusts reports whether u is on the registrable domain of the host first was
// sent to, or of one of the definition's links or endpoints: where the headers
// the definition sends, which may hold an API key, are meant to go. Legacy links are left out, as a domain the
// tracker has given up may belong to somebody else.
func (e *Engine) trusts(u, first *url.URL) bool {
	domain := registrable(u)
	same := func(o *url.URL) bool { return registrable(o) == domain }
	return same(first) || slices.ContainsFunc(e.endpoints, same) ||
		slices.ContainsFunc(e.def.Links, func(link string) bool {
			o, err := url.Parse(link)
			return err == nil && same(o)
		})
}

// registrable is the domain u's host was registered as (tracker.example for
// dl.tracker.example), or the host itself for an address or a local name.
func registrable(u *url.URL) string {
	host := strings.ToLower(u.Hostname())
	// A page may write in punycode a name its definition spells out.
	if ascii, err := idna.Lookup.ToASCII(host); err == nil {
		host = ascii
	}
	if net.ParseIP(host) != nil {
		return host
	}
	if d, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil {
		return d
	}
	return host
}

// decode reads a body in the charset its Content-Type names, else the
// definition's encoding.
func (e *Engine) decode(raw []byte, contentType string) (string, error) {
	enc := e.encoding
	if _, params, err := mime.ParseMediaType(contentType); err == nil {
		if cs := params["charset"]; cs != "" {
			if named, err := htmlindex.Get(cs); err == nil {
				enc = named
			}
		}
	}
	if enc == nil || enc == unicode.UTF8 {
		return string(raw), nil
	}
	out, err := enc.NewDecoder().Bytes(raw)
	if err != nil {
		return "", fmt.Errorf("decode %s body: %w", e.def.Encoding, err)
	}
	return string(out), nil
}

// bytesIn encodes s in the definition's encoding.
func (e *Engine) bytesIn(s string) ([]byte, error) {
	if e.encoding == nil {
		return []byte(s), nil
	}
	return e.encoding.NewEncoder().Bytes([]byte(s))
}

// urlEncode is Prowlarr's UrlEncode(encoding): the value's bytes in the
// definition's encoding, escaped as WebUtility.UrlEncode escapes them.
func (e *Engine) urlEncode(s string) (string, error) {
	b, err := e.bytesIn(s)
	if err != nil {
		return "", err
	}
	return webURLEncode(b), nil
}

func (e *Engine) urlDecode(s string) (string, error) {
	var out bytes.Buffer
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '+':
			out.WriteByte(' ')
		case c == '%' && i+2 < len(s):
			n, err := strconv.ParseUint(s[i+1:i+3], 16, 8)
			if err != nil {
				out.WriteByte(c)
				continue
			}
			out.WriteByte(byte(n))
			i += 2
		default:
			out.WriteByte(c)
		}
	}
	if e.encoding == nil {
		return out.String(), nil
	}
	b, err := e.encoding.NewDecoder().Bytes(out.Bytes())
	return string(b), err
}

// queryString is GetQueryString: keys as written, values encoded.
func (e *Engine) queryString(pairs [][2]string, sep string) (string, error) {
	if sep == "" {
		sep = "&"
	}
	parts := make([]string, 0, len(pairs))
	for _, p := range pairs {
		v, err := e.urlEncode(p[1])
		if err != nil {
			return "", err
		}
		parts = append(parts, p[0]+"="+v)
	}
	return strings.Join(parts, sep), nil
}

// resolve is ResolvePath: a path relative to the site, or to base when given.
func (e *Engine) resolve(path string, base *url.URL) (*url.URL, error) {
	if base == nil {
		base = e.site
	}
	ref, err := url.Parse(strings.TrimSpace(path))
	if err != nil {
		return nil, err
	}
	return base.ResolveReference(ref), nil
}

// redactLink is a URL as an error message may carry it: a tracker puts the
// passkey or API key in the query, and these errors are logged and recorded
// on spans.
func redactLink(link string) string {
	u, err := url.Parse(link)
	if err != nil {
		return "<unparseable url>"
	}
	return otelx.RedactURL(u)
}

// headers renders a header block's first value per name (ParseCustomHeaders).
func (e *Engine) headers(
	block cardigann.OrderedMap[cardigann.StrList],
	v *vars,
) (map[string]string, error) {
	out := make(map[string]string, len(block))
	for _, h := range block {
		if len(h.Value) == 0 {
			continue
		}
		val, err := render(h.Value[0], v, plainText)
		if err != nil {
			return nil, err
		}
		out[h.Key] = val
	}
	return out, nil
}

func (e *Engine) baseVars() *vars {
	return &vars{
		config: e.config,
		query:  map[string]string{},
		result: map[string]string{},
		year:   strconv.Itoa(e.now().Year()),
	}
}

func logDebug(
	ctx context.Context,
	def *cardigann.Definition,
	msg string,
	args ...any,
) {
	slog.DebugContext(ctx, msg, append([]any{"definition", def.ID}, args...)...)
}
