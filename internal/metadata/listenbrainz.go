package metadata

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/otelx"
)

const (
	listenBrainzBaseURL = "https://api.listenbrainz.org/1"

	// maxListenBrainzResponse bounds one ListenBrainz answer; the largest, the
	// releases of 500 recordings, is about 220 kB.
	maxListenBrainzResponse = 4 << 20

	// listenBrainzInterval is ListenBrainz's own rule: an application never
	// makes more than one call a second, whatever its rate limit headers leave.
	listenBrainzInterval = time.Second

	// The wait after a 429 that gives none, and the longest one believed.
	listenBrainzDefaultHold = 10 * time.Second
	listenBrainzMaxHold     = time.Minute
)

var (
	ErrListenBrainzTokenMissing = errors.New(
		"metadata: listenbrainz token not configured",
	)
	ErrListenBrainzUnauthorized = errors.New("listenbrainz token rejected")
	// ErrListenBrainzChallenge is the page ListenBrainz's protection against
	// scrapers serves in place of an answer, with a 200. It is meant to stop
	// programs, so it is reported and never solved.
	ErrListenBrainzChallenge = fmt.Errorf(
		"%w: answered with a browser check instead of data", ErrUnavailable,
	)
)

// ListenBrainz is the GenrePopularityProvider implementation. MetaBrainz asks
// callers of LB Radio, which a genre's draw belongs to, for a user token.
type ListenBrainz struct {
	client   *http.Client
	token    string
	interval time.Duration

	mu sync.Mutex
	// next is when the next call may leave.
	next time.Time
}

func NewListenBrainz() (*ListenBrainz, error) {
	m := config.Get().Metadata
	token := strings.TrimSpace(
		config.SecretValue(m.ListenBrainzToken, m.ListenBrainzTokenFile),
	)
	if token == "" {
		return nil, ErrListenBrainzTokenMissing
	}
	c := *otelx.HTTPClient
	// A redirect to a subdomain would carry the token along.
	c.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &ListenBrainz{
		client: &c, token: token, interval: listenBrainzInterval,
	}, nil
}

// wait returns when the caller may send its call. A turn that comes after the
// caller's deadline is a RateLimitedError at once.
func (l *ListenBrainz) wait(ctx context.Context) error {
	for {
		l.mu.Lock()
		now := time.Now()
		d := l.next.Sub(now)
		if d <= 0 {
			l.next = now.Add(l.interval)
			l.mu.Unlock()
			return ctx.Err()
		}
		l.mu.Unlock()

		if end, ok := ctx.Deadline(); ok && end.Before(now.Add(d)) {
			return &RateLimitedError{RetryAfter: d}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(d):
		}
	}
}

// heed holds the next calls back for as long as the answer asks: a 429, or a
// window with no call left. It returns that time, 0 for none.
func (l *ListenBrainz) heed(resp *http.Response) time.Duration {
	refused := resp.StatusCode == http.StatusTooManyRequests
	if !refused && resp.Header.Get("X-RateLimit-Remaining") != "0" {
		return 0
	}
	var d time.Duration
	secs, err := strconv.ParseUint(resp.Header.Get("X-RateLimit-Reset-In"), 10, 16)
	switch {
	case err == nil:
		d = min(time.Duration(secs)*time.Second, listenBrainzMaxHold)
	case refused:
		d = listenBrainzDefaultHold
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if until := time.Now().Add(d); until.After(l.next) {
		l.next = until
	}
	return d
}

func (l *ListenBrainz) get(
	ctx context.Context,
	path string,
	params url.Values,
	out any,
) error {
	req, err := http.NewRequestWithContext(
		ctx, http.MethodGet, listenBrainzBaseURL+path+"?"+params.Encode(), nil,
	)
	if err != nil {
		return err
	}
	return l.send(req, path, out)
}

func (l *ListenBrainz) post(
	ctx context.Context,
	path string,
	in, out any,
) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(
		ctx, http.MethodPost, listenBrainzBaseURL+path, bytes.NewReader(body),
	)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	return l.send(req, path, out)
}

func (l *ListenBrainz) send(req *http.Request, path string, out any) error {
	ctx, span := tracer.Start(req.Context(), "metadata.listenbrainz.send",
		trace.WithAttributes(attribute.String("listenbrainz.endpoint", path)))
	defer span.End()

	if err := l.wait(ctx); err != nil {
		return otelx.RecordSpanError(span,
			fmt.Errorf("listenbrainz: %s: %w", path, err))
	}
	req.Header.Set("User-Agent", userAgent())
	req.Header.Set("Authorization", "Token "+l.token)
	resp, err := l.client.Do(req.WithContext(ctx))
	if err != nil {
		return otelx.RecordSpanError(span, err)
	}
	defer resp.Body.Close()

	recordProviderStatus(ctx, resp.StatusCode)
	hold := l.heed(resp)
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusTooManyRequests:
		return otelx.RecordSpanError(span, fmt.Errorf(
			"listenbrainz: %s: %w", path, &RateLimitedError{RetryAfter: hold},
		))
	case http.StatusUnauthorized:
		return otelx.RecordSpanError(span,
			fmt.Errorf("%w: %s", ErrListenBrainzUnauthorized, path))
	default:
		return otelx.RecordSpanError(span,
			fmt.Errorf("listenbrainz: %s returned %d", path, resp.StatusCode))
	}
	body := bufio.NewReader(resp.Body)
	// A short answer peeks short with an error; what is there is enough.
	if head, _ := body.Peek(64); bytes.HasPrefix(
		bytes.TrimSpace(head), []byte("<"),
	) {
		return otelx.RecordSpanError(span,
			fmt.Errorf("listenbrainz: %s: %w", path, ErrListenBrainzChallenge))
	}
	if err := otelx.DecodeJSON(
		body, maxListenBrainzResponse, out,
	); err != nil {
		return otelx.RecordSpanError(span,
			fmt.Errorf("listenbrainz: %s: %w", path, err))
	}
	return nil
}

// PopularReleaseGroups draws 500 recordings at random from the more listened
// half of the genre's, so two calls answer different release groups.
func (l *ListenBrainz) PopularReleaseGroups(
	ctx context.Context,
	genre string,
) ([]PopularReleaseGroup, error) {
	var drawn []struct {
		MBID string `json:"recording_mbid"`
	}
	if err := l.get(ctx, "/lb-radio/tags", url.Values{
		// Tags match exactly, and ListenBrainz holds them in lower case.
		"tag":       {strings.ToLower(genre)},
		"operator":  {"or"},
		"pop_begin": {"50"},
		"pop_end":   {"100"},
		"count":     {"500"},
	}, &drawn); err != nil {
		return nil, err
	}
	if len(drawn) == 0 {
		return nil, nil
	}

	recordings := make([]string, len(drawn))
	for i, r := range drawn {
		recordings[i] = r.MBID
	}
	var details map[string]struct {
		Release struct {
			GroupMBID string `json:"release_group_mbid"`
		} `json:"release"`
	}
	if err := l.post(ctx, "/metadata/recording/", map[string]any{
		"recording_mbids": recordings, "inc": "release",
	}, &details); err != nil {
		return nil, err
	}
	var groups []string
	seen := map[string]bool{"": true}
	for _, r := range recordings {
		if id := details[r].Release.GroupMBID; !seen[id] {
			seen[id] = true
			groups = append(groups, id)
		}
	}
	// ListenBrainz answers 400 to an empty list.
	if len(groups) == 0 {
		return nil, nil
	}

	var counts []struct {
		MBID      string `json:"release_group_mbid"`
		Listeners uint32 `json:"total_user_count"`
	}
	if err := l.post(ctx, "/popularity/release-group", map[string]any{
		"release_group_mbids": groups,
	}, &counts); err != nil {
		return nil, err
	}
	out := make([]PopularReleaseGroup, len(counts))
	for i, c := range counts {
		out[i] = PopularReleaseGroup{MBID: c.MBID, Listeners: c.Listeners}
	}
	slices.SortStableFunc(out, func(a, b PopularReleaseGroup) int {
		return cmp.Compare(b.Listeners, a.Listeners)
	})
	return out, nil
}
