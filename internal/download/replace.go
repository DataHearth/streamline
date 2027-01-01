package download

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"slices"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/ent/mediafile"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/events"
	"github.com/datahearth/streamline/internal/indexer"
	"github.com/datahearth/streamline/internal/otelx"
)

const (
	// MaxReplacements is how many times in a row one download is replaced on
	// its own. A title whose every release is dead stops costing searches.
	MaxReplacements = 3
	// steadyBeforeActing is how long the monitor must have watched a download
	// without a gap or a halt before anything is decided about it: a client
	// that was just resumed or restarted gets the time to find its peers.
	steadyBeforeActing = 30 * time.Minute
)

var (
	// ErrStillDownloading answers a replacement of a download that finished
	// or, on its own, received data or was halted since it was found stalled.
	ErrStillDownloading = errors.New("the download moved on since it stalled")
	// ErrNotOurs answers an automatic replacement of a torrent that does not
	// carry streamline's mark in its client: whoever took it off wants the
	// torrent left alone.
	ErrNotOurs = errors.New(
		"the torrent is not marked as streamline's in its download client",
	)
	// errSameName is a release whose torrent has the name of one its client
	// holds, most often the one it would replace: both would write to one
	// folder, and removing either with its files would take the other's.
	errSameName = errors.New(
		"another torrent in the download client has the same name on disk",
	)
	// errUnknownHash is a release whose info hash cannot be read before it is
	// added, so nothing can say whether the client already holds it.
	errUnknownHash = errors.New("the release does not state its info hash")
)

// fetchError is a release whose .torrent or magnet could not be had: the
// indexer's failure or a dead link, never the download client's.
type fetchError struct{ err error }

func (e *fetchError) Error() string { return "fetch torrent: " + e.err.Error() }
func (e *fetchError) Unwrap() error { return e.err }

// TryNextRelease reports whether a refused replacement is about the release
// alone, so that the next best one may still do. Anything else (no space, a
// full engine, a client that does not answer) would refuse that one too.
func TryNextRelease(err error) bool {
	if _, ok := errors.AsType[*fetchError](err); ok {
		return true
	}
	return slices.ContainsFunc([]error{
		ErrTorrentAlreadyExists, ErrNoWantedFiles, ErrUntrustedSource,
		ErrUnsafeTorrentName, ErrCueImage, ErrTorrentRefused,
		errSameName, errUnknownHash,
	}, func(target error) bool { return errors.Is(err, target) })
}

// StalledDownload is a download due to be replaced.
type StalledDownload struct {
	Record *ent.DownloadRecord
	Idle   time.Duration
	// Upgrade is set when everything it is for already has its file: it is
	// refused, and nothing takes its place.
	Upgrade bool
}

// Replacer is what replaces stalled downloads. The caller finds the release.
type Replacer interface {
	// DueStalled lists the downloads an automatic search picked that have
	// received nothing for download.stall_timeout and that may be acted on now,
	// the longest stalled first.
	DueStalled(ctx context.Context) ([]StalledDownload, error)
	// CheckStalled is what must hold for rec to be replaced by hand: its client
	// answers and its torrent has not finished.
	CheckStalled(ctx context.Context, rec *ent.DownloadRecord) error
	// ReplaceStalled downloads result in place of rec. When it returns an
	// error rec and its torrent are as they were.
	ReplaceStalled(
		ctx context.Context,
		rec *ent.DownloadRecord,
		result indexer.SearchResult,
		byHand bool,
	) (*ent.DownloadRecord, error)
	// RefuseStalled blocks rec's release and removes its torrent, with nothing
	// in its place. ErrStillDownloading when it came back to life since
	// DueStalled listed it.
	RefuseStalled(ctx context.Context, rec *ent.DownloadRecord) error
}

var _ Replacer = (*download)(nil)

type replacingKey struct{}

// replacing is the record a grab takes over from.
type replacing struct {
	rec    *ent.DownloadRecord
	byHand bool
}

func replacingFrom(ctx context.Context) *replacing {
	r, _ := ctx.Value(replacingKey{}).(*replacing)
	return r
}

// stalledTorrent finds rec's torrent among everything its client holds. One
// the client no longer has is nil. Unless byHand, one that lost streamline's
// mark is ErrNotOurs.
func (d *download) stalledTorrent(
	ctx context.Context,
	rec *ent.DownloadRecord,
	byHand bool,
) (*Torrent, Client, error) {
	dc, ok := config.FindDownloadClient(rec.DownloadClientName)
	if !ok {
		return nil, nil, fmt.Errorf(
			"download client %q not found", rec.DownloadClientName)
	}
	client, err := d.buildClient(dc)
	if err != nil {
		return nil, nil, err
	}
	torrents, err := listAll(ctx, client)
	if err != nil {
		return nil, nil, err
	}
	t := findTorrent(torrents, rec.TorrentHash)
	if t != nil && !byHand && unmarked(dc, t) {
		return nil, nil, ErrNotOurs
	}
	return t, client, nil
}

// listAll is every torrent the client holds, streamline's or not: what says
// whether a hash or a name on disk is taken.
func listAll(ctx context.Context, client Client) ([]Torrent, error) {
	list := client.ListTorrents
	if l, ok := client.(AllLister); ok {
		list = l.ListAllTorrents
	}
	torrents, err := list(ctx)
	if err != nil {
		return nil, fmt.Errorf("list torrents: %w", err)
	}
	return torrents, nil
}

func findTorrent(torrents []Torrent, hash string) *Torrent {
	for i := range torrents {
		if strings.EqualFold(torrents[i].Hash, hash) {
			return &torrents[i]
		}
	}
	return nil
}

// unmarked reports a torrent without the mark streamline puts on its own.
// Deluge has none to put: every torrent there is Foreign, and the record is the
// proof, since AddTorrent refuses a torrent the daemon already holds.
func unmarked(dc config.DownloadClientEntry, t *Torrent) bool {
	return t.Foreign && dc.ClientType != "deluge"
}

// finished reports a torrent with nothing left to download.
func finished(t *Torrent) bool {
	return t.Status == StatusSeeding || t.Status == StatusCompleted
}

// stillStalled reports whether what made rec due for a decision of its own holds
// now, t being its torrent read just before: its time is up by the monitor's
// clock, and the torrent is trying, unfinished, and shows nothing the monitor
// has not counted. An indexer search takes minutes, so this is asked again on
// the far side of one.
func (d *download) stillStalled(rec *ent.DownloadRecord, t *Torrent) bool {
	wait, off := config.Get().Download.StallWait()
	idle, ready := d.idle.ready(rec.ID, time.Now())
	return !off && ready && idle >= wait &&
		!t.Halted && !finished(t) && !d.idle.ahead(rec.ID, t)
}

func (d *download) CheckStalled(
	ctx context.Context,
	rec *ent.DownloadRecord,
) error {
	t, _, err := d.stalledTorrent(ctx, rec, true)
	if err != nil {
		return err
	}
	if t != nil && finished(t) {
		return ErrStillDownloading
	}
	return nil
}

func (d *download) DueStalled(ctx context.Context) ([]StalledDownload, error) {
	wait, off := config.Get().Download.StallWait()
	if off {
		return nil, nil
	}
	ctx, span := tracer.Start(ctx, "download.due_stalled")
	defer span.End()

	recs, err := d.db.ListStallableRecords(ctx)
	if err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	now := time.Now()
	unproven := d.unprovenReplacement(ctx, recs)
	var due []StalledDownload
	for _, rec := range recs {
		idle, ready := d.idle.ready(rec.ID, now)
		if !rec.Automatic || !ready || idle < wait {
			continue
		}
		upgrade, err := d.db.RecordTitleHoldsFile(ctx, rec)
		if err != nil {
			return nil, otelx.RecordSpanError(span, err)
		}
		if !upgrade && (rec.Replacements >= MaxReplacements ||
			unproven != nil && unproven.ID != rec.ID ||
			SearchedInVain(rec, idle, now) &&
				now.Before(rec.ReplaceSearchedAt.Add(SearchAgainAfter(wait)))) {
			continue
		}
		due = append(due, StalledDownload{
			Record: rec, Idle: idle, Upgrade: upgrade,
		})
	}
	slices.SortStableFunc(due, func(a, b StalledDownload) int {
		return int(b.Idle/time.Second) - int(a.Idle/time.Second)
	})
	due = slices.DeleteFunc(due, func(s StalledDownload) bool {
		ok, err := d.releaseAtFault(ctx, s.Record)
		if err != nil {
			slog.DebugContext(ctx, "stalled download left alone",
				"record.id", s.Record.ID, "error", err)
		}
		return !ok
	})
	span.SetAttributes(attribute.Int("downloads.due", len(due)))
	return due, nil
}

// unprovenReplacement is the record, among recs, of an automatic replacement
// sent to the client grabs go to that has received nothing yet, nil for none.
// While there is one, no other download is replaced: when a client can reach
// nobody, every release stalls, and replacing them all would refuse a library's
// worth of good ones. Data that client delivered to any other download since
// then shows it is not the client.
//
// There is no time limit on it, and a replacement at MaxReplacements counts
// too: three releases in a row without a byte are no reason to trust the client
// more. The next download that works lifts it, or a person who cancels or
// replaces the silent one.
func (d *download) unprovenReplacement(
	ctx context.Context,
	recs []*ent.DownloadRecord,
) *ent.DownloadRecord {
	dc, ok := config.PickDownloadClient()
	if !ok {
		return nil
	}
	for _, rec := range recs {
		if rec.Status != downloadrecord.StatusDownloading ||
			rec.DownloadClientName != dc.Name || rec.Replacements == 0 ||
			d.idle.receivedAny(rec) ||
			d.idle.deliveredSince(dc.Name, rec.CreateTime) {
			continue
		}
		// What the tracker saw is gone with the process, and a small torrent can
		// finish between two of its readings.
		done, err := d.db.ClientFinishedGrabSince(ctx, dc.Name, rec.CreateTime)
		if err != nil {
			slog.WarnContext(ctx, "check a download client's last grabs failed",
				"client", dc.Name, "error", err)
		}
		if !done {
			return rec
		}
	}
	return nil
}

// releaseAtFault looks at a stalled download's torrent one last time and
// reports whether its release is what stalled it. A disk without room for the
// rest, or partial files that are gone, stall any release: the clock starts
// again and the release is not blamed.
func (d *download) releaseAtFault(
	ctx context.Context,
	rec *ent.DownloadRecord,
) (bool, error) {
	t, client, err := d.stalledTorrent(ctx, rec, false)
	if err != nil {
		return false, err
	}
	if t == nil || t.Halted || finished(t) {
		return false, nil
	}
	reason := ""
	if spacer, ok := client.(FreeSpacer); ok && t.Size > 0 {
		free, err := spacer.FreeSpace(ctx)
		if err == nil && t.Size-t.Done > free {
			reason = "what is left does not fit on the download disk"
		}
	}
	if reason == "" && d.partialFilesGone(rec, t) {
		reason = "its partial files are gone"
	}
	if reason == "" {
		return true, nil
	}
	slog.WarnContext(ctx, "a stalled download is not its release's fault",
		"record.id", rec.ID, "reason", reason)
	d.idle.reset(rec.ID)
	return false, nil
}

// partialFilesGone reports a torrent of the builtin engine that holds data
// whose files are no longer on disk. Another client's files may be on another
// host, so nothing is said of those.
func (d *download) partialFilesGone(rec *ent.DownloadRecord, t *Torrent) bool {
	dc, ok := config.FindDownloadClient(rec.DownloadClientName)
	if !ok || dc.ClientType != "builtin" || t.Done == 0 || t.Name == "" {
		return false
	}
	path, err := downloadSavePath(t.Name)
	if err != nil {
		return false
	}
	// A single file is downloaded under a .part name.
	for _, p := range []string{path, path + ".part"} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			return false
		}
	}
	return true
}

func (d *download) ReplaceStalled(
	ctx context.Context,
	rec *ent.DownloadRecord,
	result indexer.SearchResult,
	byHand bool,
) (*ent.DownloadRecord, error) {
	ctx, span := tracer.Start(ctx, "download.replace_stalled",
		trace.WithAttributes(
			attribute.Int64("record.id", int64(rec.ID)),
			attribute.String("release.title", result.Title),
			attribute.Bool("replace.by_hand", byHand),
		))
	defer span.End()

	rep := &replacing{rec: rec, byHand: byHand}
	t, _, err := d.stalledTorrent(ctx, rec, byHand)
	if err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	switch {
	case t == nil && !byHand:
		// Gone from its client: the monitor's orphan pass settles the record.
		return nil, otelx.RecordSpanError(span, ErrTorrentNotFound)
	case t != nil && (finished(t) || !byHand && !d.stillStalled(rec, t)):
		return nil, otelx.RecordSpanError(span, ErrStillDownloading)
	}

	ctx = context.WithValue(ctx, replacingKey{}, rep)
	var (
		movieID, episodeID, albumID, bookID uint32
		episodes                            []uint32
	)
	switch e := rec.Edges; {
	case e.Movie != nil:
		movieID = e.Movie.ID
	case e.AnchorEpisode != nil:
		episodeID = e.AnchorEpisode.ID
		for _, ep := range e.Episodes {
			episodes = append(episodes, ep.ID)
		}
		ctx = Scoped(ctx, rec.Scope)
	case e.Album != nil:
		albumID = e.Album.ID
	case e.Book != nil:
		bookID = e.Book.ID
	}
	created, err := d.grab(
		ctx, result, movieID, episodeID, albumID, bookID,
		mediafile.BookKind(rec.BookKind), episodes,
	)
	if err != nil {
		return nil, otelx.RecordSpanError(span, err)
	}
	d.idle.forget(rec.ID)
	slog.InfoContext(ctx, "stalled download replaced",
		"record.id", rec.ID, "release", rec.Title,
		"replacement.id", created.ID, "replacement", created.Title)
	d.recordReplaced(ctx, rec, created)
	d.settleStalledTorrent(ctx)
	return created, nil
}

func (d *download) RefuseStalled(
	ctx context.Context,
	rec *ent.DownloadRecord,
) error {
	ctx, span := tracer.Start(ctx, "download.refuse_stalled",
		trace.WithAttributes(attribute.Int64("record.id", int64(rec.ID))))
	defer span.End()

	t, _, err := d.stalledTorrent(ctx, rec, false)
	switch {
	case err != nil:
		return otelx.RecordSpanError(span, err)
	case t == nil:
		return otelx.RecordSpanError(span, ErrTorrentNotFound)
	case !d.stillStalled(rec, t):
		return otelx.RecordSpanError(span, ErrStillDownloading)
	}
	if err := d.db.RefuseStalledRecord(
		ctx,
		d.stalledRecord(rec, "refused"),
	); err != nil {
		return otelx.RecordSpanError(span, err)
	}
	d.idle.forget(rec.ID)
	slog.InfoContext(ctx, "stalled upgrade refused, the title keeps its file",
		"record.id", rec.ID, "release", rec.Title)
	if err := d.ReconcileStrandedMedia(ctx); err != nil {
		slog.WarnContext(ctx, "refuse stalled: reverting the record's media failed",
			"record.id", rec.ID, "error", err)
	}
	d.settleStalledTorrent(ctx)
	return nil
}

// settleStalledTorrent removes what the transaction just before it owes. A
// failure is retried by the pass that runs every minute.
func (d *download) settleStalledTorrent(ctx context.Context) {
	if err := d.RemoveOwedTorrents(ctx); err != nil {
		slog.WarnContext(ctx, "removing a stalled torrent failed, will retry",
			"error", err)
	}
}

// stalledRecord is the refusal of rec. The word stalled is what the stats file
// the failure under.
func (d *download) stalledRecord(
	rec *ent.DownloadRecord,
	outcome string,
) db.StalledRecord {
	idle := d.idle.get(rec)
	return db.StalledRecord{
		ID: rec.ID,
		Reason: fmt.Sprintf(
			"stalled: received nothing for %s, %s",
			idle.Truncate(time.Minute), outcome,
		),
		//nolint:gosec // clamped
		IdleSeconds: uint32(min(idle/time.Second, math.MaxUint32)),
	}
}

func (d *download) recordReplaced(
	ctx context.Context,
	old, created *ent.DownloadRecord,
) {
	scope, id, ok := cancelledOwner(old)
	if !ok {
		return
	}
	p := map[string]any{
		"release_title":  created.Title,
		"replaced_title": old.Title,
		"size_bytes":     created.Size,
	}
	if old.BookKind != "" {
		p["book_kind"] = string(old.BookKind)
	}
	if err := events.Record(
		ctx, nil, events.TypeDownloadReplaced, scope, id, p,
	); err != nil {
		slog.WarnContext(ctx, "record download replacement event failed",
			"record.id", old.ID, "error", err)
	}
}

// checkReplacement refuses a release that cannot stand in for the stalled one
// whatever the client says: the caller holds hash's grab lock.
//
// The client must not have the torrent already. When filing the replacement
// fails, the torrent just added is removed with its files, and one that was
// there before would be somebody's.
func (d *download) checkReplacement(
	ctx context.Context,
	client Client,
	rep *replacing,
	src TorrentSource,
	hash string,
) error {
	if raw, err := hex.DecodeString(hash); err != nil || len(raw) != 20 {
		return errUnknownHash
	}
	if strings.EqualFold(hash, rep.rec.TorrentHash) {
		return ErrTorrentAlreadyExists
	}
	used, err := d.db.TorrentHashesInUse(ctx, []string{hash})
	if err != nil {
		return err
	}
	if len(used) > 0 {
		return ErrTorrentAlreadyExists
	}
	torrents, err := listAll(ctx, client)
	if err != nil {
		return err
	}
	if findTorrent(torrents, hash) != nil {
		return ErrTorrentAlreadyExists
	}
	if name := torrentName(src); name != "" &&
		slices.ContainsFunc(
			torrents,
			func(t Torrent) bool { return t.Name == name },
		) {
		return errSameName
	}
	return nil
}

// removeWithOwnData removes a torrent with its data, unless another torrent of
// the client has the same name: both write to one folder, and the files are
// the other's too. torrents is the client's listing.
func removeWithOwnData(
	ctx context.Context,
	client Client,
	torrents []Torrent,
	hash string,
) error {
	var name string
	if t := findTorrent(torrents, hash); t != nil {
		name = t.Name
	}
	shared := slices.ContainsFunc(torrents, func(t Torrent) bool {
		return name != "" && t.Name == name && !strings.EqualFold(t.Hash, hash)
	})
	if shared {
		slog.WarnContext(ctx,
			"a refused release's files were kept: another torrent has the same name",
			"hash", hash, "torrent", name)
	}
	return client.RemoveTorrent(ctx, hash, !shared)
}

// fileReplacement files the replacement whose torrent client just accepted.
// The stalled torrent is read once more first: one that came back to life
// keeps its place. On any refusal the new torrent is removed
// again, its files with it.
func (d *download) fileReplacement(
	ctx context.Context,
	client Client,
	rep *replacing,
	p db.CreateDownloadRecordParams,
) (*ent.DownloadRecord, error) {
	rec, err := d.fileReplacementRecord(ctx, rep, p)
	if err == nil {
		return rec, nil
	}
	// The caller may have hung up; its torrent must go all the same.
	undo, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	torrents, rerr := listAll(undo, client)
	if rerr == nil {
		rerr = removeWithOwnData(undo, client, torrents, p.TorrentHash)
	}
	if rerr != nil {
		slog.WarnContext(
			ctx,
			"a replacement that could not be filed is still in its client, will retry",
			"client",
			p.DownloadClientName,
			"hash",
			p.TorrentHash,
			"error",
			rerr,
		)
		if oerr := d.db.OweTorrentRemoval(
			undo, p.DownloadClientName, p.TorrentHash,
		); oerr != nil {
			slog.ErrorContext(ctx,
				"a torrent no record uses is left in its client",
				"client", p.DownloadClientName, "hash", p.TorrentHash,
				"error", oerr)
		}
	}
	return nil, err
}

func (d *download) fileReplacementRecord(
	ctx context.Context,
	rep *replacing,
	p db.CreateDownloadRecordParams,
) (*ent.DownloadRecord, error) {
	t, _, err := d.stalledTorrent(ctx, rep.rec, rep.byHand)
	if err != nil {
		return nil, err
	}
	// By hand, a trickle of data does not call off what a person asked for.
	if t != nil && (finished(t) ||
		!rep.byHand && !d.stillStalled(rep.rec, t)) ||
		t == nil && !rep.byHand {
		return nil, ErrStillDownloading
	}
	p.Automatic = true
	p.ReplaceMode = rep.rec.ReplaceMode
	if !rep.byHand {
		p.Replacements = rep.rec.Replacements + 1
	}
	old := d.stalledRecord(rep.rec, "replaced")
	if rep.byHand && d.idle.get(rep.rec) < stalledAfter {
		old = db.StalledRecord{
			ID: rep.rec.ID, Reason: "replaced by hand", Alive: true,
		}
	}
	return d.db.ReplaceDownloadRecord(
		events.SuppressDownloadStatus(ctx), old, p, rep.byHand,
	)
}

// NextStep is what will become of a stalled download on its own.
type NextStep string

const (
	// NextReplace: another release takes over at the given time, if there is
	// one.
	NextReplace NextStep = "replace"
	// NextRefuse: the title has its file, so the release is refused at the
	// given time and nothing takes its place.
	NextRefuse NextStep = "refuse"
	// NextSearch: no other release was found; the next search is at the given
	// time.
	NextSearch NextStep = "search_again"
	// NextNothing: a person picked it, so it stays.
	NextNothing NextStep = "stays"
	// NextUnmarked: its torrent lost streamline's mark in its client, so it is
	// left to whoever took it off.
	NextUnmarked NextStep = "unmarked"
	// NextOldClient: its client is too old to keep streamline's mark, so
	// nothing tells its own torrents from others.
	NextOldClient NextStep = "old_client"
	// NextOther: another download of the title is in flight, and it stays until
	// that one ends.
	NextOther NextStep = "other_download"
	// NextHold: the last replacement sent to the download client has received
	// nothing either, so nothing is replaced until something arrives.
	NextHold NextStep = "client_hold"
	// NextLimit: it already follows MaxReplacements stalled downloads.
	NextLimit NextStep = "limit"
)

// SearchAgainAfter is how long a stalled download with no other release waits
// before the indexers are asked again: as long as it takes to stall, and never
// less than the cooldown of a search that found nothing.
func SearchAgainAfter(wait time.Duration) time.Duration {
	cooldown, err := time.ParseDuration(config.Get().Library.NoMatchCooldown)
	if err != nil {
		return wait
	}
	return max(wait, cooldown)
}

// markStep says why the mark of t, rec's torrent, keeps rec from being replaced
// on its own; empty when it does not.
func markStep(
	ctx context.Context,
	dc config.DownloadClientEntry,
	client Client,
	t *Torrent,
) NextStep {
	if !unmarked(dc, t) {
		return ""
	}
	if c, ok := client.(MarkIgnorer); ok {
		old, err := c.IgnoresMark(ctx)
		if err != nil {
			slog.DebugContext(ctx, "queue: the client's version is unknown",
				"client", dc.Name, "error", err)
		}
		if old {
			return NextOldClient
		}
	}
	return NextUnmarked
}

// nextStep says what will become of rec, stalled for idle, and when. The zero
// step is a download nothing is planned for: the setting is off, or its kind
// is never replaced. blocked is what markStep says of its torrent, unproven the
// replacement everything else waits on, if any.
func (d *download) nextStep(
	ctx context.Context,
	rec *ent.DownloadRecord,
	idle time.Duration,
	blocked NextStep,
	unproven *ent.DownloadRecord,
	now time.Time,
) (NextStep, time.Time) {
	wait, off := config.Get().Download.StallWait()
	if off || !Replaceable(rec) {
		return "", time.Time{}
	}
	if !rec.Automatic {
		return NextNothing, time.Time{}
	}
	if blocked != "" {
		return blocked, time.Time{}
	}
	steady := d.idle.steadyAt(rec.ID, now)
	notBefore := func(at time.Time) time.Time {
		if at.Before(steady) {
			return steady
		}
		return at
	}
	due := notBefore(now.Add(max(0, wait-idle)))
	upgrade, err := d.db.RecordTitleHoldsFile(ctx, rec)
	covered := false
	if err == nil && !upgrade {
		covered, err = d.db.OtherDownloadInFlight(ctx, rec)
	}
	switch {
	case err != nil:
		slog.DebugContext(ctx,
			"queue: what becomes of a stalled download is unknown",
			"record.id", rec.ID, "error", err)
		return "", time.Time{}
	case upgrade:
		return NextRefuse, due
	case rec.Replacements >= MaxReplacements:
		return NextLimit, time.Time{}
	case covered:
		return NextOther, time.Time{}
	case unproven != nil && unproven.ID != rec.ID:
		return NextHold, time.Time{}
	case SearchedInVain(rec, idle, now):
		return NextSearch, notBefore(
			rec.ReplaceSearchedAt.Add(SearchAgainAfter(wait)))
	}
	return NextReplace, due
}

// SearchedInVain reports whether the indexers were already asked for another
// release during the stall rec is in.
func SearchedInVain(
	rec *ent.DownloadRecord,
	idle time.Duration,
	now time.Time,
) bool {
	return rec.ReplaceSearchedAt != nil &&
		rec.ReplaceSearchedAt.After(now.Add(-idle))
}

// Replaceable reports whether another release can take over from rec: a movie,
// an episode, a season pack, an album or a book slot.
func Replaceable(rec *ent.DownloadRecord) bool {
	switch e := rec.Edges; {
	case rec.Uploaded || rec.TorrentHash == "":
		return false
	case e.AnchorEpisode != nil:
		return rec.Scope == downloadrecord.ScopeEpisode ||
			rec.Scope == downloadrecord.ScopeSeason
	}
	return rec.Edges.Movie != nil || rec.Edges.Album != nil ||
		rec.Edges.Book != nil
}
