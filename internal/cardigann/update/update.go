// Package update keeps the catalog of Cardigann definitions current with
// upstream and brings the copy each configured built-in indexer carries
// along — Prowlarr's IndexerDefinitionUpdateService, with one difference
// that matters: a change that would move a configured tracker to other
// domains, or change how its login works, is held until an administrator
// approves it. A definition is code that receives the tracker credentials;
// an upstream edit should not re-point them unseen.
//
// The catalog lives in memory (internal/cardigann/definitions); an indexer's
// entry names the upstream commit its definition is read at, and the
// version itself is kept under the data directory. What is held, or was
// turned down, is forgotten on restart and worked out again by the next
// run.
package update

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/hexops/gotextdiff"
	"github.com/hexops/gotextdiff/myers"
	"github.com/hexops/gotextdiff/span"

	"github.com/datahearth/streamline/internal/cardigann"
	"github.com/datahearth/streamline/internal/cardigann/definitions"
	"github.com/datahearth/streamline/internal/cardigann/engine"
	"github.com/datahearth/streamline/internal/cardigann/snapshot"
	"github.com/datahearth/streamline/internal/config"
)

// ErrNoUpdate is an approval or rejection for a definition with no update
// held.
var ErrNoUpdate = errors.New("no update is held for that definition")

// ErrChanged is an approval of an update whose reasons grew since it was held,
// as an indexer it is for was edited: the new ones are to be read first.
var ErrChanged = errors.New(
	"an indexer this update is for has changed: read the reasons again",
)

var (
	// mu serialises fetches, runs, approvals and rejections.
	mu   sync.Mutex
	held = map[string]Pending{}
	// rejected maps a file to the upstream sha256 an administrator turned
	// down; that version is not proposed again, a later one is.
	rejected = map[string]string{}
)

// Pending is a new version of a definition configured indexers run, held
// for an administrator: one that re-points its hosts or its login, or any
// change at all when the configuration is read-only.
type Pending struct {
	File     string
	Name     string
	Reasons  []string
	Indexers []string
	// Commit is the upstream revision of the new version.
	Commit string
	// Diff runs from the version the first of Indexers is pinned to. One from
	// each version an indexer turned out to run since follows it.
	Diff string
	spec []byte
	// have is the version at each commit Indexers were pinned to, nil for one
	// that does not read.
	have map[string][]byte
}

// addReasons adds those p does not list yet, and reports whether there were any.
func (p *Pending) addReasons(reasons []string) bool {
	before := len(p.Reasons)
	for _, r := range reasons {
		if !slices.Contains(p.Reasons, r) {
			p.Reasons = append(p.Reasons, r)
		}
	}
	return len(p.Reasons) > before
}

// Result says what a run did.
type Result struct {
	Commit string
	// Current is a run that found upstream where the catalog already was.
	Current bool
	// Applied names the indexers moved to a new version of their definition.
	Applied []string
	// Held names the definitions held for an administrator.
	Held    []string
	Warning string
}

// Fetch puts upstream's newest commit in force as the catalog, unless it
// already is.
func Fetch(ctx context.Context, client *http.Client) (Result, error) {
	mu.Lock()
	defer mu.Unlock()
	return fetch(ctx, client)
}

// Ensure fetches the catalog when nothing has been fetched since the
// process started.
func Ensure(ctx context.Context, client *http.Client) error {
	mu.Lock()
	defer mu.Unlock()
	if definitions.Current() != nil {
		return nil
	}
	_, err := fetch(ctx, client)
	return err
}

func fetch(ctx context.Context, client *http.Client) (Result, error) {
	up, err := snapshot.Latest(ctx, client)
	if err != nil {
		return Result{}, err
	}
	res := Result{Commit: up.Commit}
	if s := definitions.Current(); s != nil && s.Upstream().Commit == up.Commit {
		res.Current = true
		return res, nil
	}
	cat, defs, warning, err := snapshot.Fetch(ctx, client, up)
	if err != nil {
		return res, err
	}
	res.Warning = warning
	definitions.Install(definitions.NewSet(cat, defs))
	return res, nil
}

// Run fetches upstream and brings every configured built-in indexer to the
// catalog's version of its definition: a change that leaves its hosts and
// its login alone is pinned in its entry, any other is held. A definition
// upstream no longer carries, or that this converter refuses, leaves the
// indexers running it on the version they are pinned to. Kept versions no
// entry is pinned to any more are removed.
func Run(ctx context.Context, client *http.Client) (Result, error) {
	mu.Lock()
	defer mu.Unlock()
	res, err := fetch(ctx, client)
	if err != nil {
		return res, err
	}
	set := definitions.Current()
	commit := set.Upstream().Commit
	cfg := config.Get()
	apply := map[string][]config.IndexerEntry{}
	next := map[string]Pending{}
	for _, ix := range cfg.Indexers {
		if ix.Protocol != "cardigann" || ix.Cardigann == nil {
			continue
		}
		file, pinned := ix.Cardigann.Definition, ix.Cardigann.Commit
		latest, err := set.Raw(file)
		if errors.Is(err, definitions.ErrNotFound) {
			continue
		}
		if err != nil {
			return res, err
		}
		if pinned == commit {
			if _, err := definitions.Resolve(
				ctx, client, cfg.DataDir, file, commit,
			); err != nil {
				return res, err
			}
			continue
		}
		def, err := definitions.Decode(latest)
		if err != nil {
			return res, err
		}
		var have []byte
		var reasons []string
		if pinned != "" {
			have, err = definitions.Resolve(ctx, client, cfg.DataDir, file, pinned)
			if err == nil {
				reasons, err = trustChanges(have, latest, ix.Cardigann)
			}
			if err != nil {
				reasons = []string{
					"the pinned version does not read: " + err.Error(),
				}
			}
		}
		reasons = append(removals(def, ix, cfg.ReadOnly), reasons...)
		if bytes.Equal(bytes.TrimSpace(have), bytes.TrimSpace(latest)) {
			continue
		}
		// A version turned down stays so once an edit clears its reasons.
		if rejected[file] == sourceSHA(latest) {
			continue
		}
		if len(reasons) == 0 && !cfg.ReadOnly {
			apply[file] = append(apply[file], ix)
			continue
		}
		p, ok := next[file]
		if !ok {
			p = Pending{
				File: file, Name: def.Name, Commit: commit, spec: latest,
				have: map[string][]byte{},
				Diff: diff(file, string(have), string(latest)),
			}
		}
		p.Indexers = append(p.Indexers, ix.Name)
		p.have[pinned] = have
		p.addReasons(reasons)
		next[file] = p
	}
	for _, file := range slices.Sorted(maps.Keys(apply)) {
		latest, err := set.Raw(file)
		if err != nil {
			return res, err
		}
		if err := pin(
			ctx,
			cfg.DataDir,
			file,
			commit,
			latest,
			apply[file],
		); errors.Is(err, config.ErrCardigannChanged) {
			slog.WarnContext(ctx, "left a definition update for the next run",
				"definition", file, "error", err)
			continue
		} else if err != nil {
			return res, err
		}
		for _, ix := range apply[file] {
			res.Applied = append(res.Applied, ix.Name)
		}
	}
	keep := map[string]bool{}
	for _, ix := range config.Get().Indexers {
		if ix.Cardigann != nil {
			keep[ix.Cardigann.Commit] = true
		}
	}
	if err := definitions.Prune(cfg.DataDir, keep); err != nil {
		slog.WarnContext(ctx, "could not remove unused built-in indexer definitions",
			"error", err)
	}
	held = next
	res.Held = slices.Sorted(maps.Keys(held))
	return res, nil
}

func pin(
	ctx context.Context,
	dataDir, file, commit string,
	spec []byte,
	read []config.IndexerEntry,
) error {
	if err := definitions.Keep(dataDir, file, commit, spec); err != nil {
		return err
	}
	return config.PinCardigann(ctx, read, commit)
}

func diff(file, a, b string) string {
	edits := myers.ComputeEdits(span.URIFromPath(file), a, b)
	return fmt.Sprint(gotextdiff.ToUnified(file, file, a, edits))
}

// List returns the updates held for approval, by file name.
func List() []Pending {
	mu.Lock()
	defer mu.Unlock()
	out := make([]Pending, 0, len(held))
	for _, p := range held {
		out = append(out, p)
	}
	slices.SortFunc(
		out,
		func(a, b Pending) int { return cmp.Compare(a.File, b.File) },
	)
	return out
}

// Approve writes a held update into the entries of the indexers it was held
// for. A read-only configuration refuses it (config.ErrReadOnly): there the
// file is edited by hand, and the next run finds the update in force.
func Approve(ctx context.Context, file string) error {
	mu.Lock()
	defer mu.Unlock()
	p, ok := held[file]
	if !ok {
		return ErrNoUpdate
	}
	def, err := definitions.Decode(p.spec)
	if err != nil {
		return err
	}
	cfg := config.Get()
	var read []config.IndexerEntry
	changed := false
	for _, ix := range cfg.Indexers {
		if !slices.Contains(p.Indexers, ix.Name) || ix.Cardigann == nil ||
			ix.Cardigann.Definition != file || ix.Cardigann.Commit == p.Commit {
			continue
		}
		read = append(read, ix)
		reasons := removals(def, ix, cfg.ReadOnly)
		have, ok := p.have[ix.Cardigann.Commit]
		if !ok {
			reasons = append(reasons, fmt.Sprintf(
				"%s runs another version since: %.7s", ix.Name, ix.Cardigann.Commit,
			))
			if have, err = definitions.Pinned(
				cfg.DataDir, file, ix.Cardigann.Commit,
			); err != nil {
				reasons = append(reasons,
					"the pinned version does not read: "+err.Error())
			}
			p.have[ix.Cardigann.Commit] = have
			p.Diff += diff(file, string(have), string(p.spec))
		}
		if have != nil {
			trust, err := trustChanges(have, p.spec, ix.Cardigann)
			if err != nil {
				trust = []string{"the pinned version does not read: " + err.Error()}
			}
			reasons = append(reasons, trust...)
		}
		changed = p.addReasons(reasons) || changed
	}
	if changed {
		held[file] = p
		return ErrChanged
	}
	if err := pin(
		ctx, cfg.DataDir, file, p.Commit, p.spec, read,
	); errors.Is(err, config.ErrCardigannChanged) {
		return ErrChanged
	} else if err != nil {
		return err
	}
	delete(held, file)
	return nil
}

// Reject keeps the version the indexers carry and remembers the refused
// one, so the next run does not propose it again; a later upstream change
// is.
func Reject(file string) error {
	mu.Lock()
	defer mu.Unlock()
	p, ok := held[file]
	if !ok {
		return ErrNoUpdate
	}
	rejected[file] = sourceSHA(p.spec)
	delete(held, file)
	return nil
}

// urlHost reads a host off an absolute URL or a scheme-relative one: a path
// written `//other.example/x` resolves against the site to another host, so
// it re-points a query or header secret as surely as `https://` does.
var urlHost = regexp.MustCompile(`(?i)(?:\bhttps?:)?//([^/"'\s?#\\]+)`)

// trustChanges names what a change does to where a definition sends things
// and how it logs in: the hosts it names (links, legacy links, any absolute
// or scheme-relative URL anywhere in it), the hosts its requests go to
// under the entry's settings, its login block, and how it builds the links it
// downloads from.
func trustChanges(
	old, next []byte,
	entry *config.CardigannIndexer,
) ([]string, error) {
	var a, b cardigann.Definition
	if err := json.Unmarshal(old, &a); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(next, &b); err != nil {
		return nil, err
	}
	var reasons []string
	ha, hb := hosts(old), hosts(next)
	settings := entry.Resolved()
	had, _ := engine.Fit(&a, settings)
	fits, _ := engine.Fit(&b, settings)
	from, unreadA := engine.Endpoints(&a, siteOf(&a, entry), had)
	to, unreadB := engine.Endpoints(&b, siteOf(&b, entry), fits)
	if !samePaths(&a, &b, had, fits) {
		if unreadA != nil {
			reasons = append(reasons,
				"cannot tell where its requests go now: "+unreadA.Error())
		}
		if unreadB != nil {
			reasons = append(reasons,
				"cannot tell where its requests go after the update: "+
					unreadB.Error())
		}
	}
	for _, u := range from {
		ha[strings.ToLower(u.Host)] = true
	}
	known := hosts([]byte(strings.Join(a.Links, "\n")))
	for _, u := range from {
		known[strings.ToLower(u.Host)] = true
	}
	reached := map[string]bool{}
	for _, u := range to {
		h := strings.ToLower(u.Host)
		hb[h] = true
		reached[h] = !known[h]
	}
	var added, gone []string
	for h := range hb {
		// A host the old version only mentioned, a legacy link say, is new
		// once requests go there.
		if !ha[h] || reached[h] {
			added = append(added, h)
		}
	}
	for h := range ha {
		if !hb[h] {
			gone = append(gone, h)
		}
	}
	slices.Sort(added)
	slices.Sort(gone)
	if len(added) > 0 {
		reasons = append(reasons, "new domains: "+strings.Join(added, ", "))
	}
	if len(gone) > 0 {
		reasons = append(reasons, "dropped domains: "+strings.Join(gone, ", "))
	}
	la, err := json.Marshal(a.Login)
	if err != nil {
		return nil, err
	}
	lb, err := json.Marshal(b.Login)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(la, lb) {
		reasons = append(reasons, "login changed")
	}
	// Settings that do not read were told of above.
	ra, errA := engine.LinkRecipe(&a, had)
	rb, errB := engine.LinkRecipe(&b, fits)
	if errA == nil && errB == nil && ra != rb {
		reasons = append(reasons, "builds its download links another way")
	}
	return reasons, nil
}

// samePaths reports whether both versions send requests to the same paths under
// the entry's settings, and by default: a mistyped setting may be cleared later.
func samePaths(a, b *cardigann.Definition, had, fits map[string]string) bool {
	for _, s := range [][2]map[string]string{{had, fits}, {nil, nil}} {
		was, errA := engine.PathRecipe(a, s[0])
		is, errB := engine.PathRecipe(b, s[1])
		if errA != nil || errB != nil || was != is {
			return false
		}
	}
	return true
}

// siteOf is the site an entry runs def at: its own while def still has it.
func siteOf(def *cardigann.Definition, entry *config.CardigannIndexer) string {
	if _, err := engine.Site(def, entry.Site); err != nil {
		return ""
	}
	return entry.Site
}

// removals names what config.PinCardigann takes out of an entry for def to
// run: the settings it refuses, and a site it no longer has. A read-only
// configuration is edited by hand, so there they say what to edit. They name the
// entry, so that one says nothing of another under the same definition.
func removals(
	def *cardigann.Definition,
	ix config.IndexerEntry,
	readOnly bool,
) []string {
	settings := "drops settings of %s: %s"
	site := "site %s of %s is gone, its first link takes over"
	if readOnly {
		settings = "remove these settings of %s from the config file: %s"
		site = "site %s is gone, remove it from %s in the config file"
	}
	var out []string
	entry := ix.Cardigann
	if _, refused := engine.Fit(def, entry.Resolved()); len(refused) > 0 {
		out = append(out, fmt.Sprintf(
			settings, ix.Name, strings.Join(refused, ", "),
		))
	}
	if _, err := engine.Site(def, entry.Site); err != nil {
		out = append(out, fmt.Sprintf(site, entry.Site, ix.Name))
	}
	return out
}

func hosts(raw []byte) map[string]bool {
	out := map[string]bool{}
	for _, m := range urlHost.FindAllSubmatch(raw, -1) {
		out[strings.ToLower(string(m[1]))] = true
	}
	return out
}

func sourceSHA(raw []byte) string {
	var d struct {
		Source *cardigann.Source `json:"source"`
	}
	if json.Unmarshal(raw, &d) != nil || d.Source == nil {
		return ""
	}
	return d.Source.SHA256
}
