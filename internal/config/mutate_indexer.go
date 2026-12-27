package config

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/datahearth/streamline/internal/cardigann/engine"
)

var (
	ErrIndexerExists   = errors.New("indexer name already exists")
	ErrIndexerNotFound = errors.New("indexer not found")
)

// IndexerPatch carries optional field updates. A blank APIKey preserves the
// existing key, unless host, port or TLS move it to another destination: then
// the key must be entered again (ErrSecretRequired).
type IndexerPatch struct {
	Host     *string
	Port     *uint16
	Path     *string
	UseSSL   *bool
	APIKey   *string
	Protocol *string
	Priority *uint8
	Enabled  *bool
	Private  *bool
	// Cardigann edits a built-in indexer's block; nil leaves it alone.
	Cardigann *CardigannPatch
}

// CardigannPatch edits a built-in indexer's definition block. Settings
// replaces the settings — but a secret one sent empty or left out keeps its
// stored value, since the API never returns one to send back — unless the
// definition changes, which starts the settings over, or the edit moves
// where the secrets are sent: another of the definition's links, or a
// proxy they will now pass through. Then every stored secret must be sent
// again (ErrSecretRequired), as a moved host asks for a Torznab key. Proxy
// "" clears it. Commit pins the definition's version, which the API takes
// from the catalog when the definition changes.
type CardigannPatch struct {
	Definition *string
	Commit     *string
	Site       *string
	Settings   map[string]string
	Proxy      *string
}

// apply merges p into the block it edits.
func (p CardigannPatch) apply(
	c *Config,
	ix IndexerEntry,
) (*CardigannIndexer, error) {
	if NamesSettingFile(p.Settings) {
		return nil, ErrSettingFileOnly
	}
	old := ix.Cardigann
	next := &CardigannIndexer{}
	if old != nil {
		*next = *old
		next.Settings = maps.Clone(old.Settings)
	}
	if p.Definition != nil && *p.Definition != next.Definition {
		for k, v := range next.Settings {
			if strings.HasSuffix(k, SettingFileSuffix) && v != "" {
				return nil, ErrSecretFileDestination
			}
		}
		next.Definition, next.Settings, next.Site = *p.Definition, nil, ""
	}
	if p.Commit != nil {
		next.Commit = *p.Commit
	}
	if p.Site != nil {
		next.Site = *p.Site
	}
	if p.Proxy != nil {
		next.Proxy = *p.Proxy
	}
	if p.Settings == nil && len(next.Settings) == 0 {
		return next, nil
	}
	nix := ix
	nix.Cardigann = next
	def, err := c.CardigannDefinition(nix)
	if err != nil {
		return nil, err
	}
	moved := false
	if old != nil && next.Definition == old.Definition {
		to, err := engine.Site(def, next.Site)
		if err != nil {
			return nil, err
		}
		// A stored definition that no longer reads cannot say where the
		// secrets went before, so they are asked for again.
		moved = true
		if prev, err := c.CardigannDefinition(ix); err == nil {
			if from, err := engine.Site(prev, old.Site); err == nil {
				moved = from.String() != to.String() || next.Proxy != old.Proxy
			}
		}
	}
	// Non-secret settings come from the patch when it carries any, else
	// stay; a secret only ever comes from the patch or the store, and a
	// setting read from a file only from the file.
	merged := maps.Clone(next.Settings)
	if p.Settings != nil {
		merged = maps.Clone(p.Settings)
	}
	for _, s := range def.Settings {
		if file, ok := next.SettingFile(s.Name); ok {
			switch {
			case p.Settings[s.Name] != "":
				return nil, ErrSecretFileManaged
			case moved && s.Secret:
				return nil, ErrSecretFileDestination
			}
			delete(merged, s.Name)
			merged[s.Name+SettingFileSuffix] = file
			continue
		}
		if !s.Secret {
			continue
		}
		if p.Settings[s.Name] != "" {
			merged[s.Name] = p.Settings[s.Name]
			continue
		}
		stored := next.Settings[s.Name]
		switch {
		case stored == "":
			delete(merged, s.Name)
		case moved:
			return nil, ErrSecretRequired
		default:
			merged[s.Name] = stored
		}
	}
	next.Settings = merged
	return next, nil
}

// NamesSettingFile reports whether settings hold a key ending SettingFileSuffix,
// which only the config file may write (ErrSettingFileOnly).
func NamesSettingFile(settings map[string]string) bool {
	for k := range settings {
		if strings.HasSuffix(k, SettingFileSuffix) {
			return true
		}
	}
	return false
}

func AddIndexer(ctx context.Context, e IndexerEntry) error {
	return Update(ctx, func(c *Config) error {
		for _, x := range c.Indexers {
			if x.Name == e.Name {
				return ErrIndexerExists
			}
		}
		if e.Protocol == "cardigann" {
			if e.Cardigann != nil && NamesSettingFile(e.Cardigann.Settings) {
				return ErrSettingFileOnly
			}
			if err := c.CheckCardigann(e); err != nil {
				return err
			}
		}
		c.Indexers = append(c.Indexers, e)
		slog.InfoContext(ctx, "indexer added", "name", e.Name)
		return nil
	})
}

func UpdateIndexer(ctx context.Context, name string, p IndexerPatch) error {
	return Update(ctx, func(c *Config) error {
		idx := -1
		for i, x := range c.Indexers {
			if x.Name == name {
				idx = i
				break
			}
		}
		if idx < 0 {
			return ErrIndexerNotFound
		}
		e := c.Indexers[idx]
		if e.APIKeyFile != "" && p.APIKey != nil && *p.APIKey != "" {
			return ErrSecretFileManaged
		}
		if p.Host != nil {
			e.Host = *p.Host
		}
		if p.Port != nil {
			e.Port = *p.Port
		}
		if p.Path != nil {
			e.Path = *p.Path
		}
		if p.UseSSL != nil {
			e.UseSSL = *p.UseSSL
		}
		if p.APIKey != nil && *p.APIKey != "" {
			e.APIKey = *p.APIKey
		}
		if p.Protocol != nil {
			e.Protocol = *p.Protocol
			if e.Protocol != "cardigann" {
				e.Cardigann = nil
			}
		}
		if p.Priority != nil {
			e.Priority = *p.Priority
		}
		if p.Enabled != nil {
			e.Enabled = *p.Enabled
		}
		if p.Private != nil {
			e.Private = *p.Private
		}
		prev := c.Indexers[idx]
		if hostDestination(e.Host, e.Port, e.UseSSL) !=
			hostDestination(prev.Host, prev.Port, prev.UseSSL) {
			if err := guardMovedSecret(
				&e.APIKey,
				e.APIKeyFile,
				p.APIKey,
				true,
			); err != nil {
				return err
			}
		}
		if p.Cardigann != nil {
			next, err := p.Cardigann.apply(c, e)
			if err != nil {
				return err
			}
			e.Cardigann = next
		}
		if e.Protocol == "cardigann" {
			if err := c.CheckCardigann(e); err != nil {
				return err
			}
		}
		c.Indexers[idx] = e
		slog.InfoContext(ctx, "indexer updated", "name", name)
		return nil
	})
}

// PinCardigann pins built-in indexers to upstream commit's version of their
// definition, which must be kept already (definitions.Resolve), and takes out
// what it refuses. One no longer as in read, which that version was judged on,
// is ErrCardigannChanged.
func PinCardigann(ctx context.Context, read []IndexerEntry, commit string) error {
	names := make([]string, len(read))
	for i, ix := range read {
		names[i] = ix.Name
	}
	return Update(ctx, func(c *Config) error {
		for i, x := range c.Indexers {
			at := slices.Index(names, x.Name)
			if at < 0 || x.Cardigann == nil {
				continue
			}
			if !reflect.DeepEqual(x.Cardigann, read[at].Cardigann) {
				return fmt.Errorf("indexer %q: %w", x.Name, ErrCardigannChanged)
			}
			next := *x.Cardigann
			next.Commit = commit
			x.Cardigann = &next
			def, err := c.CardigannDefinition(x)
			if err != nil {
				return fmt.Errorf("indexer %q: %w", x.Name, err)
			}
			_, refused := engine.Fit(def, next.Resolved())
			gone := ""
			if _, err := engine.Site(def, next.Site); err != nil {
				gone, next.Site = next.Site, ""
			}
			if len(refused) > 0 || gone != "" {
				slog.WarnContext(
					ctx,
					"took out what a built-in indexer's new definition version refuses",
					"indexer.name",
					x.Name,
					"settings",
					strings.Join(refused, ", "),
					"site",
					gone,
				)
			}
			next.Settings = maps.Clone(next.Settings)
			for _, name := range refused {
				delete(next.Settings, name)
				delete(next.Settings, name+SettingFileSuffix)
			}
			if err := c.CheckCardigann(x); err != nil {
				return fmt.Errorf("indexer %q: %w", x.Name, err)
			}
			c.Indexers[i] = x
		}
		slog.InfoContext(ctx, "built-in indexers moved to a new definition version",
			"indexer.names", strings.Join(names, ", "), "upstream.commit", commit)
		return nil
	})
}

func DeleteIndexer(ctx context.Context, name string) error {
	return Update(ctx, func(c *Config) error {
		found := false
		next := make([]IndexerEntry, 0, len(c.Indexers))
		for _, x := range c.Indexers {
			if x.Name == name {
				found = true
				continue
			}
			next = append(next, x)
		}
		if !found {
			return ErrIndexerNotFound
		}
		c.Indexers = next
		slog.InfoContext(ctx, "indexer deleted", "name", name)
		return nil
	})
}
