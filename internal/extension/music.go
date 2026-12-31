package extension

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"unicode/utf8"

	extism "github.com/extism/go-sdk"
)

// The query bounds of Streamline's own release search, which a genre shares.
const (
	musicQueryMin = 2
	musicQueryMax = 200
)

var (
	errMusicDenied = &MusicError{
		Code:    MusicCodeDenied,
		Message: "music_requests is not granted to this extension",
	}
	errMusicUnavailable = &MusicError{
		Code:    MusicCodeUnavailable,
		Message: "adding music is not available on this server",
	}
	errMusicBusy = &MusicError{
		Code:    MusicCodeBusy,
		Message: "two music searches are already running for this extension",
	}
	errMusicQuery = &MusicError{
		Code:    MusicCodeInvalid,
		Message: "the query must be 2 to 200 characters",
	}
	errMusicGenre = &MusicError{
		Code:    MusicCodeInvalid,
		Message: "the genre must be 2 to 200 characters",
	}
	errMusicBoth = &MusicError{
		Code:    MusicCodeInvalid,
		Message: "a search takes a query or a genre, not both",
	}
)

func (r *Running) musicRequests(ctx context.Context) (MusicRequests, error) {
	if !slices.Contains(r.grants.Services, serviceMusicRequests) {
		slog.WarnContext(ctx, "Extension asked for a service it was not granted",
			"extension", r.name, "service", serviceMusicRequests)
		return nil, errMusicDenied
	}
	if r.mgr.music == nil {
		return nil, errMusicUnavailable
	}
	return r.mgr.music, nil
}

// musicSearch runs one search in a free slot, without waiting for one: the
// call holds the guest's store connection for as long as MusicBrainz takes.
func (r *Running) musicSearch(
	ctx context.Context,
	m MusicRequests,
	raw []byte,
) (MusicSearchResult, error) {
	var call MusicSearchCall
	if err := json.Unmarshal(raw, &call); err != nil {
		return MusicSearchResult{}, &MusicError{
			Code: MusicCodeInvalid, Message: err.Error(),
		}
	}
	text, search, errLength := strings.TrimSpace(call.Query), m.Search, errMusicQuery
	if genre := strings.TrimSpace(call.Genre); genre != "" {
		if text != "" {
			return MusicSearchResult{}, errMusicBoth
		}
		text, search, errLength = genre, m.SearchGenre, errMusicGenre
	}
	if n := utf8.RuneCountInString(text); n < musicQueryMin || n > musicQueryMax {
		return MusicSearchResult{}, errLength
	}
	select {
	case r.musicSlots <- struct{}{}:
	default:
		return MusicSearchResult{}, errMusicBusy
	}
	defer func() { <-r.musicSlots }()
	return search(ctx, call.UserID, text)
}

func musicSearchHost(ctx context.Context, p *extism.CurrentPlugin, stack []uint64) {
	stack[0] = musicReply(ctx, p, stack[0], func(r *Running, raw []byte) any {
		res, err := func() (MusicSearchResult, error) {
			m, err := r.musicRequests(ctx)
			if err != nil {
				return MusicSearchResult{}, err
			}
			return r.musicSearch(ctx, m, raw)
		}()
		if err != nil {
			code, msg := musicCode(err)
			return MusicSearchResult{
				Artists: []MusicArtistHit{}, Albums: []MusicAlbumHit{},
				Tracks: []MusicTrackHit{}, Error: msg, Code: code,
			}
		}
		return res
	})
}

func musicInfoHost(ctx context.Context, p *extism.CurrentPlugin, stack []uint64) {
	stack[0] = musicReply(ctx, p, stack[0], func(r *Running, _ []byte) any {
		res, err := func() (MusicInfoResult, error) {
			m, err := r.musicRequests(ctx)
			if err != nil {
				return MusicInfoResult{}, err
			}
			return m.Info(ctx)
		}()
		if err != nil {
			code, msg := musicCode(err)
			return MusicInfoResult{Error: msg, Code: code}
		}
		return res
	})
}

func musicAddHost(ctx context.Context, p *extism.CurrentPlugin, stack []uint64) {
	stack[0] = musicReply(ctx, p, stack[0], func(r *Running, raw []byte) any {
		res, err := func() (MusicAddResult, error) {
			m, err := r.musicRequests(ctx)
			if err != nil {
				return MusicAddResult{}, err
			}
			var call MusicAddCall
			if err := json.Unmarshal(raw, &call); err != nil {
				return MusicAddResult{}, &MusicError{
					Code: MusicCodeInvalid, Message: err.Error(),
				}
			}
			return m.Add(ctx, call)
		}()
		if err != nil {
			code, msg := musicCode(err)
			return MusicAddResult{Error: msg, Code: code}
		}
		return res
	})
}

func musicStateHost(ctx context.Context, p *extism.CurrentPlugin, stack []uint64) {
	stack[0] = musicReply(ctx, p, stack[0], func(r *Running, raw []byte) any {
		res, err := func() (MusicStateResult, error) {
			m, err := r.musicRequests(ctx)
			if err != nil {
				return MusicStateResult{}, err
			}
			var call MusicStateCall
			if err := json.Unmarshal(raw, &call); err != nil {
				return MusicStateResult{}, &MusicError{
					Code: MusicCodeInvalid, Message: err.Error(),
				}
			}
			return m.State(ctx, call)
		}()
		if err != nil {
			code, msg := musicCode(err)
			return MusicStateResult{Error: msg, Code: code}
		}
		return res
	})
}

func musicCode(err error) (code, message string) {
	if me, ok := errors.AsType[*MusicError](err); ok {
		return me.Code, me.Message
	}
	return MusicCodeFailed, err.Error()
}

// musicReply reads the guest's input, writes the answer into guest memory and
// returns its offset, 0 when there is nothing to answer with.
func musicReply(
	ctx context.Context,
	p *extism.CurrentPlugin,
	offset uint64,
	run func(*Running, []byte) any,
) uint64 {
	r, _ := ctx.Value(runningKey{}).(*Running)
	if r == nil {
		return 0
	}
	raw, err := p.ReadBytes(offset)
	if err != nil {
		return 0
	}
	out, err := json.Marshal(run(r, raw))
	if err != nil {
		return 0
	}
	res, err := p.WriteBytes(out)
	if err != nil {
		return 0
	}
	return res
}
