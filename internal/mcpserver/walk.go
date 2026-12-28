package mcpserver

import (
	"context"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/datahearth/streamline/internal/observability"
)

const (
	apiRoot = "/api/v1"
	// pageSize is the most a list endpoint gives at once.
	pageSize = 100
	// parallelCalls stays under the database's four read connections, which a
	// long walk would otherwise keep from the web interface.
	parallelCalls = 3
)

// page is a list endpoint's answer. Total is 0 where the endpoint has none.
type page[T any] struct {
	Items []T    `json:"items"`
	Total uint32 `json:"total"`
}

func get[T any](
	ctx context.Context,
	d Dispatcher,
	c Caller,
	path string,
	query url.Values,
) (T, error) {
	var out T
	err := d.Do(ctx, c, http.MethodGet, apiRoot+path, query, nil, &out)
	return out, err
}

func post[T any](
	ctx context.Context,
	d Dispatcher,
	c Caller,
	path string,
	query url.Values,
	body any,
) (T, error) {
	var out T
	err := d.Do(ctx, c, http.MethodPost, apiRoot+path, query, body, &out)
	return out, err
}

// walk reads every page of a list.
func walk[T any](
	ctx context.Context,
	d Dispatcher,
	c Caller,
	path string,
	query url.Values,
) ([]T, error) {
	var all []T
	for n := 1; ; n++ {
		q := url.Values{
			"page":  {strconv.Itoa(n)},
			"limit": {strconv.Itoa(pageSize)},
		}
		maps.Copy(q, query)
		p, err := get[page[T]](ctx, d, c, path, q)
		if err != nil {
			return nil, err
		}
		all = append(all, p.Items...)
		if len(p.Items) == 0 || len(all) >= int(p.Total) {
			return all, nil
		}
	}
}

// each runs do for 0 to n-1, a few at a time, and stops at the first error.
func each(
	ctx context.Context,
	n int,
	do func(ctx context.Context, i int) error,
) error {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)

	var (
		wg   sync.WaitGroup
		next atomic.Int64
	)
	for range min(n, parallelCalls) {
		wg.Go(func() {
			defer observability.RecoverPanic(
				ctx, "mcp tool", func() { stop(errPanicked) },
			)
			for ctx.Err() == nil {
				i := int(next.Add(1)) - 1
				if i >= n {
					return
				}
				if err := do(ctx, i); err != nil {
					stop(err)
					return
				}
			}
		})
	}
	wg.Wait()
	return context.Cause(ctx)
}
