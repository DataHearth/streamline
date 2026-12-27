package metadata

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/datahearth/streamline/internal/otelx"
)

// SeriesRating returns TMDB's vote average (0-10) for the series TVDB knows as
// tvdbID, 0 when TMDB does not list it or has no votes.
func (t *TMDB) SeriesRating(ctx context.Context, tvdbID uint32) (float32, error) {
	ctx, span := tracer.Start(ctx, "metadata.tmdb.find_tv",
		trace.WithAttributes(attribute.Int64("tvdb.id", int64(tvdbID))),
	)
	defer span.End()

	start := time.Now()
	outcome := "success"
	defer func() {
		tmdbDuration.Record(ctx, time.Since(start).Seconds(), metric.WithAttributes(
			attribute.String("endpoint", "find_tv"),
		))
		tmdbRequests.Add(ctx, 1, metric.WithAttributes(
			attribute.String("endpoint", "find_tv"),
			attribute.String("outcome", outcome),
		))
	}()

	var resp struct {
		TVResults []struct {
			VoteAverage float32 `json:"vote_average"`
		} `json:"tv_results"`
	}
	if err := t.get(
		ctx,
		fmt.Sprintf("/3/find/%d", tvdbID),
		url.Values{"external_source": {"tvdb_id"}},
		&resp,
	); err != nil {
		outcome = "error"
		return 0, otelx.RecordSpanError(span, fmt.Errorf("tmdb find tv: %w", err))
	}
	if len(resp.TVResults) == 0 {
		return 0, nil
	}
	return resp.TVResults[0].VoteAverage, nil
}

type ratedSeries struct {
	TVProvider
	tmdb *TMDB
}

// WithSeriesRatings fills in the rating TVDB does not have with TMDB's. A TMDB
// failure leaves the series unrated and never fails the lookup. Without a TMDB
// key p is returned as it is.
func WithSeriesRatings(p TVProvider, tmdb *TMDB) TVProvider {
	if tmdb.apiKey == "" {
		return p
	}
	return ratedSeries{TVProvider: p, tmdb: tmdb}
}

func (r ratedSeries) GetSeries(
	ctx context.Context,
	tvdbID uint32,
) (*TVDetails, error) {
	d, err := r.TVProvider.GetSeries(ctx, tvdbID)
	if err != nil {
		return nil, err
	}
	rating, err := r.tmdb.SeriesRating(ctx, tvdbID)
	if err != nil {
		slog.WarnContext(ctx, "series rating unavailable",
			"tvdb_id", tvdbID, "error", err)
		return d, nil
	}
	d.Rating = rating
	return d, nil
}
