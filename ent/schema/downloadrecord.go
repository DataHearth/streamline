package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"entgo.io/ent/schema/mixin"

	"github.com/datahearth/streamline/ent/schema/mixins"
)

// HoldReason records one failed import verification check on one source file.
type HoldReason struct {
	File     string `json:"file"`
	Check    string `json:"check"`
	Expected string `json:"expected"`
	Actual   string `json:"actual"`
}

// HoldCheckLocation is the check of a completed download whose payload is at
// neither place streamline looks for it: Expected is the convention path
// (<library.download_path>/<torrent name>), Actual the client's reported save
// path through download.path_mappings, empty when the client reports none.
// The download monitor holds such a record before the import starts and
// releases it once either path exists.
const HoldCheckLocation = "location"

type DownloadRecord struct {
	ent.Schema
}

func (DownloadRecord) Mixin() []ent.Mixin {
	return []ent.Mixin{mixins.UintID{}, mixin.Time{}}
}

func (DownloadRecord) Fields() []ent.Field {
	return []ent.Field{
		field.String("title").NotEmpty(),
		field.String("quality").Optional(),
		field.Int64("size").Optional(),
		field.Enum("status").
			Values("downloading", "importing", "completed", "failed", "pending", "dismissed", "held").
			Default("downloading"),
		field.String("torrent_hash").Optional(),
		field.String("release_group").Optional(),
		field.String("save_path").Optional(),
		field.Uint8("import_attempts").Default(0),
		field.String("failure_reason").Optional(),
		field.Time("imported_at").Optional().Nillable(),
		field.String("indexer_name").Optional(),
		field.String("download_client_name").Optional(),
		// How the importer treats episodes that already have a file. `all` is
		// an operator's explicit overwrite (manual grab); `upgrades` is the
		// scanner saying "replace what this release beats", decided per
		// episode at import time.
		field.Enum("replace_mode").
			Values("none", "upgrades", "all").
			Default("none"),
		// Why the importer stopped and asked; empty on every other status.
		field.JSON("hold_reasons", []HoldReason{}).Optional(),
		// The build (version and commit) whose importer held the record. A
		// verification hold from another build is checked again at boot.
		field.String("held_build").Optional(),
		// The reasons a re-verified record was held for, kept until its re-run
		// holds, imports or fails it: a re-run held again for the same reasons
		// files no new event, even after a retry or a restart.
		field.JSON("reverified_reasons", []HoldReason{}).Optional(),
		// Set by a resolve-import so the re-run skips verification.
		field.Bool("verification_bypassed").Default(false),
		// The file (source path) to track id a person chose, on a held album or
		// with an upload. Once set it is the whole plan: a file it leaves out is
		// not imported.
		field.JSON("track_assignments", map[string]uint32{}).Optional(),
		// The tracks among track_assignments whose library file the person chose
		// to replace. Any other track that holds a file keeps it.
		field.JSON("track_replacements", []uint32{}).Optional(),
		// The folder to album id a person chose on a held discography pack. Once
		// set it is the whole plan: a folder it leaves out is not imported.
		field.JSON("folder_assignments", map[string]uint32{}).Optional(),
		// Resolution of the episodes edge against the torrent's actual file list —
		// the indices SetWantedFiles was called with.
		field.JSON("selected_files", []int{}).Optional(),
		// Sum of the selected files' sizes, computed once at selection time —
		// the SPA's "2.1 GB of 115 GB" numerator.
		field.Int64("selected_bytes").Optional(),
		field.Enum("selection_state").
			Values("pending", "applied", "unsupported", "skipped").
			Default("skipped"),
		field.Enum("book_kind").Values("ebook", "audiobook").Optional(),
		// What a TV record covers: one episode, a season pack or a whole-series
		// pack. The anchor episode alone cannot say, a pack being filed under
		// one of its own episodes. Unset on every other record, and on a TV
		// record written before the field existed.
		field.Enum("scope").Values("episode", "season", "series").Optional(),
		// The release is blocked for the title: rejected with its download, or
		// blocked from the history with its files left alone. The automatic
		// grab paths skip a release matching a rejected
		// record of the same item (by info hash, else by title), so the next
		// missing search or feed tick does not take the same release again.
		field.Bool("rejected").Default(false),
		// When and why the release was rejected, set and cleared with rejected.
		// held: a person rejected it from the held-download dialog. by_hand:
		// they blocked it from the queue, the history or the torrents page.
		// unusable: Streamline cannot import what it holds (a CUE disc image).
		// stalled: its download received nothing for too long.
		field.Time("rejected_at").Optional().Nillable(),
		field.Enum("rejected_reason").
			Values("held", "by_hand", "unusable", "stalled").
			Optional(),
		// A client-less record whose files were uploaded into a staging
		// folder; the importer always copies from it.
		field.Bool("uploaded").Default(false),
		// The most bytes the client reported while downloading, and how long
		// the download has gone without passing that since, the time the client
		// was not trying left out. Written at most every five minutes, so a
		// restart carries on from them (download.idleTracker).
		field.Int64("progress_bytes").Default(0),
		field.Uint32("idle_seconds").Default(0),
		// An automatic search or feed picked the release, which is what lets a
		// stalled download be replaced on its own. False on a record made
		// before the field existed.
		field.Bool("automatic").Default(false),
		// How many stalled downloads in a row this one is the replacement of.
		field.Uint8("replacements").Default(0),
		// When the indexers were last searched for a release to replace this
		// download with and had none.
		field.Time("replace_searched_at").Optional().Nillable(),
		// The release that took over from this one, on the record it replaced.
		field.String("replaced_by").Optional(),
	}
}

// Indexes covers the file-selection pass's per-tick
// ListPendingSelectionRecords, whose only predicate is selection_state and
// which runs on a schedule against a table that keeps a month of completed
// records.
func (DownloadRecord) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("selection_state"),
		// status: the queue, the pending list and the 30s monitor tick all
		// filter on it. torrent_hash: the monitor's orphan sweep and the
		// torrents page look records up by hash. (update_time, id): history
		// pages order by it, and without the index each page of the infinite
		// scroll full-scans into a temp sort.
		index.Fields("status"),
		index.Fields("torrent_hash"),
		index.Fields("update_time", "id"),
		// SQLite indexes no foreign key on its own, so deleting a movie or an
		// episode scans this table for the children to detach.
		index.Edges("movie"),
		index.Edges("anchor_episode"),
		index.Edges("artist"),
		index.Edges("album"),
		index.Edges("track"),
		index.Edges("book"),
	}
}

// Edges holds the title a record is for. None of the owner edges cascades: a
// record outlives its title, since its torrent hash is how the adoption pass
// knows a torrent a client still lists, and a completed one is the builtin
// engine's permission to reap that torrent. See db.SettleOwnerlessRecords.
func (DownloadRecord) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("movie", Movie.Type).Ref("download_records").Unique(),
		edge.From("album", Album.Type).Ref("download_records").Unique(),
		edge.From("track", Track.Type).Ref("download_records").Unique(),
		edge.From("book", Book.Type).Ref("download_records").Unique(),
		// A discography pack is filed under the artist and links, through
		// albums, every album it is expected to cover. A record has album xor
		// artist.
		edge.From("artist", Artist.Type).Ref("download_records").Unique(),
		edge.To("albums", Album.Type),
		// The one episode the record is filed under: what the importer resolves
		// the show from and what grab failures are counted against. Always a
		// member of episodes.
		edge.From("anchor_episode", Episode.Type).
			Ref("anchored_download_records").
			Unique(),
		// Every episode the download is for. Includes the on-disk episodes an
		// upgrade pack replaces, which keep their "available" status — every
		// status write over this set filters on the status it moves from.
		edge.From("episodes", Episode.Type).Ref("download_records"),
	}
}
