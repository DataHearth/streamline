// faketracker is a dev-only stand-in for a torrent indexer: it generates
// season packs, albums, ebooks and audiobooks with real bytes, seeds them
// from an in-process anacrolix client, answers tracker announces, and serves
// a Torznab feed streamline can be pointed at. Built for exercising grabs and
// imports against a live dev server without touching a real tracker.
//
// Usage:
//
//	go run ./e2e/faketracker -pack "Breaking Bad:1:10" -pack "Kaamelott:2:8" \
//	    -album "Boards of Canada:Hi Scores:6" -ebook "Ted Chiang:Exhalation" \
//	    -audiobook "Ted Chiang:Exhalation:3"
//
// Name packs after titles already in the dev library — the keep-set matcher
// resolves episode files against library rows, and the feed matchers resolve
// "Creator - Title" against monitored albums and books, so an unknown title
// zero-matches and the release is dropped by design. Album tracks are tagged
// (artist, album, track number, title) so the album importer can bind them.
//
// An album's third field is a track count or its titles, "|" between them:
// the importer holds a file whose title differs from its track's, so only a
// titled album is imported without a person. A fourth field replaces the
// release name, for one the default "Artist - Album [MP3 320]" cannot spell:
//
//	-album "IC3PEAK:Skazka:Sčitaločka|Skazka|Privet:IC3PEAK.Skazka[MP3_320](2018)"
//
// -discography takes "Artist:Album:tracks[:year]", tracks as for -album. The
// albums given for one artist make one discography pack, "Artist -
// Discography (first-last) [MP3 320]", one folder per album ("year - Album",
// or "Album" without a year) holding its tracks and a rip log, the layout the
// pack importer matches against the artist's albums.
//
// -track-mb pads every track it writes to that many MiB, so a release spans
// many pieces and a file a selective grab skips is visibly not written. A
// track already on disk is kept as is, so clear -data to change it.
//
// Register
// the printed indexer entry (or POST it to /api/v1/indexers), then search and
// grab, or run the rss-sync job.
//
//	-selftest downloads the first pack through the tracker with a throwaway
//	client and exits; it is the smoke test that announce, seeding and the
//	metainfo are all coherent.
//
//	-print-host prints the address the tracker would advertise and exits, so
//	a script can write the indexer entry before the tracker is up.
//
// It runs on any host: the seeding clients skip IPv6 when the host has none,
// content goes under the OS temp directory unless -data says otherwise, and a
// -listen with no host (the default) advertises a non-loopback address of
// this machine — the builtin engine refuses a tracker on loopback or
// link-local, so 127.0.0.1 would leave every torrent fetching forever.
package main

import (
	"archive/zip"
	"bytes"
	"context"
	_ "embed"
	"encoding/binary"
	"encoding/xml"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	antorrent "github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"

	"github.com/datahearth/streamline/internal/library/audiotags"
	"github.com/datahearth/streamline/internal/testutil/nettest"
)

//go:embed testdata/track.mp3
var trackMP3 []byte

const (
	pieceLength     = 1 << 20
	episodeSize     = 8 << 20 // above library.MinEpisodeSize so files are skip candidates
	announceSeconds = 60
)

type packKind int

const (
	kindTV packKind = iota
	kindAlbum
	kindEbook
	kindAudiobook
	kindDiscography
)

type pack struct {
	kind     packKind
	title    string // show, album or book title
	creator  string // artist or author; empty for a show
	seasonLo int
	seasonHi int // == seasonLo for a single-season pack
	episodes int // per season; tracks for an album, parts for an audiobook
	// titles are an album's track titles, "Track NN" when it was given a count.
	titles []string
	year   int // an album's year within a discography, 0 when not given
	// albums are a discography's albums, each a kindAlbum pack.
	albums []*pack
	// trackBytes is the size every written track is padded to, 0 for none.
	trackBytes int

	release  string // release name, e.g. Breaking.Bad.S01.1080p.WEB-DL.x264-FAKE
	category string // torznab category attr
	files    int
	magnet   string
	torrent  []byte
	size     int64
}

type packFlags []string

func (p *packFlags) String() string { return strings.Join(*p, ",") }

func (p *packFlags) Set(v string) error {
	*p = append(*p, v)
	return nil
}

func main() {
	var packSpecs, albumSpecs, discographySpecs, ebookSpecs, audiobookSpecs packFlags
	listen := flag.String(
		"listen",
		":9117",
		"address for torznab + tracker + torrent downloads",
	)
	dataDir := flag.String(
		"data",
		filepath.Join(os.TempDir(), "streamline", "faketracker"),
		"directory for generated content",
	)
	printHost := flag.Bool(
		"print-host",
		false,
		"print the address a host-less -listen advertises, then exit",
	)
	apiKey := flag.String("apikey", "fake-key", "torznab api key to require")
	selftest := flag.Bool(
		"selftest",
		false,
		"download the first pack via the tracker, then exit",
	)
	magnets := flag.Bool(
		"magnets",
		false,
		"serve magnet links instead of .torrent enclosures",
	)
	flag.Var(
		&packSpecs,
		"pack",
		`repeatable "Title:season:episodes", e.g. "Breaking Bad:1:10"`,
	)
	flag.Var(
		&albumSpecs,
		"album",
		`repeatable "Artist:Album:tracks[:release name]", tracks a count or `+
			`"|"-separated titles, e.g. "Boards of Canada:Hi Scores:6"`,
	)
	flag.Var(
		&discographySpecs,
		"discography",
		`repeatable "Artist:Album:tracks[:year]", one pack per artist, e.g. `+
			`"Boards of Canada:Hi Scores:6:1996"`,
	)
	trackMB := flag.Int(
		"track-mb",
		0,
		"pad every written track to this many MiB (0 keeps the template size)",
	)
	flag.Var(
		&ebookSpecs,
		"ebook",
		`repeatable "Author:Title", e.g. "Ted Chiang:Exhalation"`,
	)
	flag.Var(
		&audiobookSpecs,
		"audiobook",
		`repeatable "Author:Title:parts", e.g. "Ted Chiang:Exhalation:3"`,
	)
	flag.Parse()

	if *printHost {
		ip, err := nettest.AdvertiseIP()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(ip)
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	packs, err := parsePacks(
		packSpecs, albumSpecs, discographySpecs, ebookSpecs, audiobookSpecs,
	)
	if err == nil && *trackMB < 0 {
		err = fmt.Errorf("bad -track-mb %d: must be 0 or more", *trackMB)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		flag.Usage()
		os.Exit(2)
	}
	for _, p := range packs {
		p.trackBytes = *trackMB << 20
		for _, a := range p.albums {
			a.trackBytes = p.trackBytes
		}
	}
	if err := run(
		ctx,
		packs,
		*listen,
		*dataDir,
		*apiKey,
		*selftest,
		*magnets,
	); err != nil {
		slog.ErrorContext(ctx, "faketracker failed", "err", err)
		os.Exit(1)
	}
}

func run(
	ctx context.Context,
	packs []*pack,
	listen, dataDir, apiKey string,
	selftest, magnets bool,
) error {
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	host, err := hostAddr(ln.Addr())
	if err != nil {
		return err
	}
	baseURL := "http://" + host

	for _, p := range packs {
		if berr := p.build(dataDir, baseURL+"/announce"); berr != nil {
			return berr
		}
		slog.InfoContext(
			ctx,
			"pack ready",
			"release",
			p.release,
			"files",
			p.files,
			"size",
			p.size,
		)
	}

	tr := &tracker{peers: map[string]map[string]peer{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /announce", tr.announce)
	mux.Handle("GET /torrents/{name}", torrentHandler(packs))
	mux.HandleFunc("/", torznabHandler(packs, baseURL, apiKey, magnets))
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if serr := srv.Serve(ln); serr != nil && serr != http.ErrServerClosed {
			slog.ErrorContext(ctx, "http server", "err", serr)
		}
	}()

	seeder, err := newSeeder(ctx, dataDir, packs)
	if err != nil {
		return err
	}
	defer seeder.Close()

	if selftest {
		return runSelftest(ctx, packs[0])
	}

	fmt.Printf(`
faketracker up at %s — indexer entry for the config (or POST /api/v1/indexers):

  indexers:
    - name: faketracker
      host: %s
      port: %s
      api_key: %s
      protocol: torznab
      enabled: true

Content + .torrent files under %s. Ctrl-C to stop.
`, baseURL, hostOnly(host), portOnly(host), apiKey, dataDir)

	<-ctx.Done()
	return srv.Close()
}

func parsePacks(
	tv, albums, discographies, ebooks, audiobooks []string,
) ([]*pack, error) {
	var packs []*pack
	for _, spec := range tv {
		p, err := parsePack(spec)
		if err != nil {
			return nil, err
		}
		packs = append(packs, p)
	}
	for _, spec := range albums {
		p, err := parseCreatorPack(kindAlbum, "-album", spec, true)
		if err != nil {
			return nil, err
		}
		packs = append(packs, p)
	}
	discos, err := parseDiscographies(discographies)
	if err != nil {
		return nil, err
	}
	packs = append(packs, discos...)
	for _, spec := range ebooks {
		p, err := parseCreatorPack(kindEbook, "-ebook", spec, false)
		if err != nil {
			return nil, err
		}
		packs = append(packs, p)
	}
	for _, spec := range audiobooks {
		p, err := parseCreatorPack(kindAudiobook, "-audiobook", spec, true)
		if err != nil {
			return nil, err
		}
		packs = append(packs, p)
	}
	if len(packs) == 0 {
		return nil, fmt.Errorf(
			"at least one -pack, -album, -discography, -ebook or -audiobook is required",
		)
	}
	return packs, nil
}

// parseCreatorPack reads "Creator:Title[:count]"; counted packs (album
// tracks, audiobook parts) require the third field, an ebook takes none.
func parseCreatorPack(
	kind packKind,
	flagName, spec string,
	counted bool,
) (*pack, error) {
	parts := strings.Split(spec, ":")
	want := 2
	if counted {
		want = 3
	}
	named := kind == kindAlbum && len(parts) == want+1
	if len(parts) != want && !named {
		shape := "Creator:Title"
		if counted {
			shape += ":count"
		}
		return nil, fmt.Errorf("bad %s %q: want %s", flagName, spec, shape)
	}
	p := &pack{
		kind:    kind,
		creator: strings.TrimSpace(parts[0]),
		title:   strings.TrimSpace(parts[1]),
	}
	if named {
		p.release = strings.TrimSpace(parts[3])
		if p.release == "" || strings.ContainsAny(p.release, `/\`) {
			return nil, fmt.Errorf(
				"bad %s %q: release name must be a plain folder name",
				flagName, spec,
			)
		}
	}
	if kind == kindAlbum && strings.Contains(parts[2], "|") {
		for t := range strings.SplitSeq(parts[2], "|") {
			if t = strings.TrimSpace(t); t == "" || strings.ContainsAny(t, `/\`) {
				return nil, fmt.Errorf(
					"bad %s %q: track titles must be plain file names",
					flagName, spec,
				)
			}
			p.titles = append(p.titles, t)
		}
		p.episodes = len(p.titles)
		return p, nil
	}
	if p.creator == "" || p.title == "" {
		return nil, fmt.Errorf(
			"bad %s %q: creator and title must be set",
			flagName,
			spec,
		)
	}
	if counted {
		n, err := strconv.Atoi(parts[2])
		if err != nil || n < 1 {
			return nil, fmt.Errorf(
				"bad %s %q: count must be a positive number",
				flagName,
				spec,
			)
		}
		p.episodes = n
	}
	return p, nil
}

// parseDiscographies groups "Artist:Album:tracks[:year]" specs by artist,
// in the order each artist first appears, into one discography pack each.
func parseDiscographies(specs []string) ([]*pack, error) {
	var packs []*pack
	byArtist := map[string]*pack{}
	for _, spec := range specs {
		parts := strings.Split(spec, ":")
		if len(parts) != 3 && len(parts) != 4 {
			return nil, fmt.Errorf(
				"bad -discography %q: want Artist:Album:tracks[:year]", spec,
			)
		}
		year := 0
		if len(parts) == 4 {
			y, err := strconv.Atoi(strings.TrimSpace(parts[3]))
			if err != nil || y < 1000 || y > 9999 {
				return nil, fmt.Errorf(
					"bad -discography %q: year must have four digits", spec,
				)
			}
			year = y
		}
		alb, err := parseCreatorPack(
			kindAlbum, "-discography", strings.Join(parts[:3], ":"), true,
		)
		if err != nil {
			return nil, err
		}
		if alb.creator == "" || alb.title == "" ||
			strings.ContainsAny(alb.title, `/\`) {
			return nil, fmt.Errorf(
				"bad -discography %q: artist and a plain album title must be set",
				spec,
			)
		}
		alb.year = year
		d := byArtist[alb.creator]
		if d == nil {
			d = &pack{kind: kindDiscography, creator: alb.creator}
			byArtist[alb.creator] = d
			packs = append(packs, d)
		}
		d.albums = append(d.albums, alb)
	}
	return packs, nil
}

func parsePack(spec string) (*pack, error) {
	parts := strings.Split(spec, ":")
	if len(parts) != 3 {
		return nil, fmt.Errorf("bad -pack %q: want Title:season:episodes", spec)
	}
	lo, hi, ok := strings.Cut(parts[1], "-")
	seasonLo, err := strconv.Atoi(lo)
	if err != nil || seasonLo < 1 {
		return nil, fmt.Errorf(
			"bad -pack %q: season must be N or N-M",
			spec,
		)
	}
	seasonHi := seasonLo
	if ok {
		seasonHi, err = strconv.Atoi(hi)
		if err != nil || seasonHi < seasonLo {
			return nil, fmt.Errorf(
				"bad -pack %q: season range must be N-M with M >= N",
				spec,
			)
		}
	}
	episodes, err := strconv.Atoi(parts[2])
	if err != nil || episodes < 1 {
		return nil, fmt.Errorf(
			"bad -pack %q: episodes must be a positive number",
			spec,
		)
	}
	return &pack{
		title:    strings.TrimSpace(parts[0]),
		seasonLo: seasonLo,
		seasonHi: seasonHi,
		episodes: episodes,
	}, nil
}

// build writes the pack's files to disk and authors its metainfo. Episode
// files carry per-file byte patterns so no two pieces hash alike.
func (p *pack) build(dataDir, announce string) error {
	var write func(dir string) error
	switch p.kind {
	case kindAlbum:
		// "Creator - Title" is what splitCreatorTitle wants, [MP3 320] is the
		// format tier of the embedded template.
		if p.release == "" {
			p.release = fmt.Sprintf("%s - %s [MP3 320]", p.creator, p.title)
		}
		p.category = "3000"
		write = p.writeAlbum
	case kindDiscography:
		// "Discography" is what library.ParseMusicRelease reads as a pack.
		p.release = fmt.Sprintf("%s - Discography%s [MP3 320]",
			p.creator, p.yearSpan())
		p.category = "3000"
		write = p.writeDiscography
	case kindEbook:
		p.release = fmt.Sprintf("%s - %s (EPUB)", p.creator, p.title)
		p.category = "7020"
		write = p.writeEbook
	case kindAudiobook:
		p.release = fmt.Sprintf(
			"%s - %s (Unabridged) [MP3] Audiobook",
			p.creator,
			p.title,
		)
		p.category = "3030"
		write = p.writeAudiobook
	default:
		dotted := strings.ReplaceAll(p.title, " ", ".")
		span := fmt.Sprintf("S%02d", p.seasonLo)
		if p.seasonHi > p.seasonLo {
			// library.ParseSeasonSpan reads S01-S05 as a multi-season integral.
			span = fmt.Sprintf("S%02d-S%02d", p.seasonLo, p.seasonHi)
		}
		p.release = fmt.Sprintf("%s.%s.1080p.WEB-DL.x264-FAKE", dotted, span)
		p.category = "5000"
		write = p.writeSeasons
	}
	dir := filepath.Join(dataDir, p.release)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("mkdir pack dir: %w", err)
	}
	if err := write(dir); err != nil {
		return err
	}
	return p.author(dataDir, dir, announce)
}

func (p *pack) writeSeasons(dir string) error {
	dotted := strings.ReplaceAll(p.title, " ", ".")
	span := fmt.Sprintf("S%02d", p.seasonLo)
	if p.seasonHi > p.seasonLo {
		span = fmt.Sprintf("S%02d-S%02d", p.seasonLo, p.seasonHi)
	}
	for season := p.seasonLo; season <= p.seasonHi; season++ {
		for ep := 1; ep <= p.episodes; ep++ {
			name := fmt.Sprintf(
				"%s.S%02dE%02d.1080p.WEB-DL.x264-FAKE.mkv",
				dotted,
				season,
				ep,
			)
			if err := writePattern(
				filepath.Join(dir, name),
				episodeSize,
				byte(uint(season*16+ep)&0xFF),
			); err != nil {
				return err
			}
		}
	}
	sidecars := map[string]string{
		fmt.Sprintf("%s.%s.nfo", dotted, span):                "faketracker release\n",
		fmt.Sprintf("%s.S%02dE01.en.srt", dotted, p.seasonLo): "1\n00:00:00,000 --> 00:00:01,000\nfake\n",
	}
	for name, body := range sidecars {
		if err := os.WriteFile(
			filepath.Join(dir, name),
			[]byte(body),
			0o644,
		); err != nil {
			return fmt.Errorf("write sidecar: %w", err)
		}
	}
	return nil
}

// writeTrack copies the embedded MP3 template and retags it so the album
// importer can bind the file to a track by number. An existing file is kept
// as is: the tag writer's frame order is not stable, so rewriting would move
// the infohash on every restart while live records still point at the old one.
func (p *pack) writeTrack(dir, name, title string, n int) error {
	path := filepath.Join(dir, name)
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	if err := os.WriteFile(path, trackMP3, 0o644); err != nil {
		return fmt.Errorf("write track: %w", err)
	}
	if err := audiotags.Write(path, audiotags.Tags{
		audiotags.KeyArtist:      {p.creator},
		audiotags.KeyAlbumArtist: {p.creator},
		audiotags.KeyAlbum:       {p.title},
		audiotags.KeyTitle:       {title},
		audiotags.KeyTrackNumber: {strconv.Itoa(n)},
		audiotags.KeyDiscNumber:  {"1"},
	}, audiotags.Policy{}); err != nil {
		return err
	}
	return padTrack(path, p.trackBytes, byte(uint(n)&0xFF))
}

// padTrack grows a tagged track to size bytes. The filler goes before a
// trailing ID3v1 tag, which readers look for in the last 128 bytes, and never
// holds 0xFF, so no reader takes it for an MPEG frame sync.
func padTrack(path string, size int, seed byte) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("open track: %w", err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat track: %w", err)
	}
	if int64(size) <= st.Size() {
		return nil
	}
	var tag []byte
	if st.Size() >= 128 {
		last := make([]byte, 128)
		if _, err := f.ReadAt(last, st.Size()-128); err != nil {
			return fmt.Errorf("read track tail: %w", err)
		}
		if string(last[:3]) == "TAG" {
			tag = last
		}
	}
	filler := make([]byte, int64(size)-st.Size())
	for i := range filler {
		b := byte(i)*31 + seed
		if b == 0xFF {
			b = 0xFE
		}
		filler[i] = b
	}
	at := st.Size() - int64(len(tag))
	if _, err := f.WriteAt(append(filler, tag...), at); err != nil {
		return fmt.Errorf("pad track: %w", err)
	}
	return f.Close()
}

func (p *pack) writeAlbum(dir string) error {
	for n := 1; n <= p.episodes; n++ {
		title := fmt.Sprintf("Track %02d", n)
		if len(p.titles) > 0 {
			title = p.titles[n-1]
		}
		name := fmt.Sprintf("%02d - %s.mp3", n, title)
		if err := p.writeTrack(dir, name, title, n); err != nil {
			return err
		}
	}
	return nil
}

// yearSpan is " (first-last)" over a discography's album years, " (year)"
// for one, "" when no album has one.
func (p *pack) yearSpan() string {
	lo, hi := 0, 0
	for _, a := range p.albums {
		if a.year == 0 {
			continue
		}
		if lo == 0 || a.year < lo {
			lo = a.year
		}
		hi = max(hi, a.year)
	}
	switch lo {
	case 0:
		return ""
	case hi:
		return fmt.Sprintf(" (%d)", lo)
	default:
		return fmt.Sprintf(" (%d-%d)", lo, hi)
	}
}

func (p *pack) writeDiscography(dir string) error {
	for _, a := range p.albums {
		name := a.title
		if a.year != 0 {
			name = fmt.Sprintf("%d - %s", a.year, a.title)
		}
		sub := filepath.Join(dir, name)
		if err := os.MkdirAll(sub, 0o755); err != nil {
			return fmt.Errorf("mkdir album dir: %w", err)
		}
		if err := a.writeAlbum(sub); err != nil {
			return err
		}
		log := filepath.Join(sub, a.title+".log")
		if _, err := os.Stat(log); err == nil {
			continue
		}
		if err := os.WriteFile(
			log, []byte("faketracker rip log: "+a.title+"\n"), 0o644,
		); err != nil {
			return fmt.Errorf("write rip log: %w", err)
		}
	}
	return nil
}

func (p *pack) writeAudiobook(dir string) error {
	for n := 1; n <= p.episodes; n++ {
		name := fmt.Sprintf("%s - Part %02d.mp3", p.title, n)
		if err := p.writeTrack(
			dir,
			name,
			fmt.Sprintf("Track %02d", n),
			n,
		); err != nil {
			return err
		}
	}
	return nil
}

// writeEbook authors a minimal EPUB: a stored mimetype entry first, the
// container pointing at an OPF that carries the title and author.
func (p *pack) writeEbook(dir string) error {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	mt, err := zw.CreateHeader(&zip.FileHeader{Name: "mimetype", Method: zip.Store})
	if err != nil {
		return err
	}
	if _, err := mt.Write([]byte("application/epub+zip")); err != nil {
		return err
	}
	var title, creator bytes.Buffer
	if err := xml.EscapeText(&title, []byte(p.title)); err != nil {
		return err
	}
	if err := xml.EscapeText(&creator, []byte(p.creator)); err != nil {
		return err
	}
	entries := map[string]string{
		"META-INF/container.xml": `<?xml version="1.0"?><container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles><rootfile full-path="content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`,
		"content.opf":            `<?xml version="1.0"?><package xmlns="http://www.idpf.org/2007/opf" xmlns:opf="http://www.idpf.org/2007/opf" unique-identifier="id" version="2.0"><metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>` + title.String() + `</dc:title><dc:creator opf:role="aut">` + creator.String() + `</dc:creator><dc:identifier id="id">urn:faketracker:` + title.String() + `</dc:identifier><dc:language>en</dc:language></metadata><manifest><item id="c" href="c.xhtml" media-type="application/xhtml+xml"/></manifest><spine><itemref idref="c"/></spine></package>`,
		"c.xhtml":                `<html xmlns="http://www.w3.org/1999/xhtml"><body><p>faketracker</p></body></html>`,
	}
	for _, name := range []string{"META-INF/container.xml", "content.opf", "c.xhtml"} {
		w, err := zw.Create(name)
		if err != nil {
			return err
		}
		if _, err := w.Write([]byte(entries[name])); err != nil {
			return err
		}
	}
	if err := zw.Close(); err != nil {
		return err
	}
	name := fmt.Sprintf("%s - %s.epub", p.creator, p.title)
	if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
		return nil
	}
	if err := os.WriteFile(
		filepath.Join(dir, name),
		buf.Bytes(),
		0o644,
	); err != nil {
		return fmt.Errorf("write epub: %w", err)
	}
	return nil
}

// author builds the metainfo over dir, seeds the magnet and saves the
// .torrent beside the content.
func (p *pack) author(dataDir, dir, announce string) error {
	info := metainfo.Info{PieceLength: pieceLength}
	if err := info.BuildFromFilePath(dir); err != nil {
		return fmt.Errorf("build metainfo: %w", err)
	}
	infoBytes, err := bencode.Marshal(info)
	if err != nil {
		return fmt.Errorf("marshal info: %w", err)
	}
	mi := metainfo.MetaInfo{Announce: announce, InfoBytes: infoBytes}
	var buf bytes.Buffer
	if err := mi.Write(&buf); err != nil {
		return fmt.Errorf("write torrent: %w", err)
	}
	p.torrent = buf.Bytes()
	p.size = info.TotalLength()
	p.files = len(info.Files)
	p.magnet = fmt.Sprintf(
		"magnet:?xt=urn:btih:%s&dn=%s&tr=%s",
		metainfo.HashBytes(infoBytes).HexString(),
		url.QueryEscape(p.release),
		url.QueryEscape(announce),
	)
	if err := os.WriteFile(
		filepath.Join(dataDir, p.release+".torrent"),
		p.torrent,
		0o644,
	); err != nil {
		return fmt.Errorf("save torrent file: %w", err)
	}
	return nil
}

// writePattern skips rewriting an existing full-size file so restarts reuse
// content — the infohash must stay stable across runs for live records.
func writePattern(path string, size int, seed byte) error {
	if st, err := os.Stat(path); err == nil && st.Size() == int64(size) {
		return nil
	}
	buf := make([]byte, size)
	for i := range buf {
		buf[i] = byte(i)*31 + seed
	}
	if err := os.WriteFile(path, buf, 0o644); err != nil {
		return fmt.Errorf("write episode file: %w", err)
	}
	return nil
}

func newSeeder(
	ctx context.Context,
	dataDir string,
	packs []*pack,
) (*antorrent.Client, error) {
	cc := antorrent.NewDefaultClientConfig()
	cc.DataDir = dataDir
	cc.Seed = true
	cc.NoDHT = true
	cc.ListenPort = 0
	cc.DisableIPv6 = !nettest.IPv6()
	client, err := antorrent.NewClient(cc)
	if err != nil {
		return nil, fmt.Errorf("seeder client: %w", err)
	}
	for _, p := range packs {
		mi, merr := metainfo.Load(bytes.NewReader(p.torrent))
		if merr != nil {
			client.Close()
			return nil, fmt.Errorf("reload torrent: %w", merr)
		}
		t, terr := client.AddTorrent(mi)
		if terr != nil {
			client.Close()
			return nil, fmt.Errorf("seed %s: %w", p.release, terr)
		}
		<-t.GotInfo()
		if verr := t.VerifyDataContext(ctx); verr != nil {
			client.Close()
			return nil, fmt.Errorf("verify %s: %w", p.release, verr)
		}
		slog.InfoContext(
			ctx,
			"seeding",
			"release",
			p.release,
			"infohash",
			t.InfoHash().HexString(),
		)
	}
	return client, nil
}

// runSelftest leeches the first pack with a throwaway client, proving the
// tracker hands out the seeder and the seeder hands out the bytes.
func runSelftest(ctx context.Context, p *pack) error {
	root := filepath.Join(os.TempDir(), "streamline")
	if err := os.MkdirAll(root, 0o755); err != nil {
		return fmt.Errorf("selftest tmp: %w", err)
	}
	tmp, err := os.MkdirTemp(root, "faketracker-selftest-")
	if err != nil {
		return fmt.Errorf("selftest tmp: %w", err)
	}
	defer func() {
		if rerr := os.RemoveAll(tmp); rerr != nil {
			slog.DebugContext(ctx, "selftest cleanup", "err", rerr)
		}
	}()

	cc := antorrent.NewDefaultClientConfig()
	cc.DataDir = tmp
	cc.NoDHT = true
	cc.ListenPort = 0
	cc.DisableIPv6 = !nettest.IPv6()
	client, err := antorrent.NewClient(cc)
	if err != nil {
		return fmt.Errorf("selftest client: %w", err)
	}
	defer client.Close()

	mi, err := metainfo.Load(bytes.NewReader(p.torrent))
	if err != nil {
		return fmt.Errorf("selftest load: %w", err)
	}
	t, err := client.AddTorrent(mi)
	if err != nil {
		return fmt.Errorf("selftest add: %w", err)
	}
	<-t.GotInfo()
	t.DownloadAll()

	deadline := time.After(90 * time.Second)
	for t.BytesMissing() > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline:
			return fmt.Errorf(
				"selftest timed out: %d of %d bytes missing",
				t.BytesMissing(), t.Length(),
			)
		case <-time.After(500 * time.Millisecond):
		}
	}
	slog.InfoContext(ctx, "selftest ok", "release", p.release, "bytes", t.Length())
	return nil
}

// ---- tracker ----

type peer struct {
	ip   net.IP
	port uint16
}

func (p peer) String() string { return fmt.Sprintf("%s:%d", p.ip, p.port) }

type tracker struct {
	mu    sync.Mutex
	peers map[string]map[string]peer // infohash -> "ip:port" -> peer
}

func (tr *tracker) announce(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	infoHash := q.Get("info_hash")
	port, err := strconv.ParseUint(q.Get("port"), 10, 16)
	if infoHash == "" || err != nil {
		http.Error(w, "bad announce", http.StatusBadRequest)
		return
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		http.Error(w, "bad remote", http.StatusBadRequest)
		return
	}
	ip := net.ParseIP(host).To4()
	if ip == nil {
		// The seeder and dev server are IPv4-local; a v6 peer has no slot in
		// the compact format this tracker speaks.
		http.Error(w, "ipv4 only", http.StatusBadRequest)
		return
	}

	tr.mu.Lock()
	if tr.peers[infoHash] == nil {
		tr.peers[infoHash] = map[string]peer{}
	}
	self := peer{ip: ip, port: uint16(port)}
	if q.Get("event") == "stopped" {
		delete(tr.peers[infoHash], self.String())
	} else {
		tr.peers[infoHash][self.String()] = self
	}
	var compact []byte
	for _, p := range tr.peers[infoHash] {
		compact = append(compact, p.ip...)
		compact = binary.BigEndian.AppendUint16(compact, p.port)
	}
	tr.mu.Unlock()
	// One line per announce is what tells a client that never asked from one
	// that asked and was handed nobody.
	slog.InfoContext(r.Context(), "announce",
		"infohash", fmt.Sprintf("%x", infoHash), "peer", self.String(),
		"event", q.Get("event"), "left", q.Get("left"),
		"peers", len(compact)/6)

	body, err := bencode.Marshal(map[string]any{
		"interval": announceSeconds,
		"peers":    compact,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/plain")
	if _, werr := w.Write(body); werr != nil {
		slog.DebugContext(r.Context(), "announce write", "err", werr)
	}
}

// ---- torznab ----

func torrentHandler(packs []*pack) http.Handler {
	byName := make(map[string][]byte, len(packs))
	for _, p := range packs {
		byName[p.release+".torrent"] = p.torrent
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := byName[r.PathValue("name")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/x-bittorrent")
		if _, err := w.Write(body); err != nil {
			slog.DebugContext(r.Context(), "torrent write", "err", err)
		}
	})
}

const capsXML = `<?xml version="1.0" encoding="UTF-8"?>
<caps>
  <server title="faketracker"/>
  <limits max="100" default="50"/>
  <searching>
    <search available="yes" supportedParams="q"/>
    <tv-search available="yes" supportedParams="q,season,ep"/>
    <movie-search available="yes" supportedParams="q"/>
  </searching>
  <categories>
    <category id="3000" name="Audio"><subcat id="3030" name="Audio/Audiobook"/></category>
    <category id="5000" name="TV"/>
    <category id="7000" name="Books"><subcat id="7020" name="Books/EBook"/></category>
  </categories>
</caps>`

// torznabHandler answers every search flavor with every pack in the requested
// categories (all of them without cat=) — streamline's own parser and matcher
// do the rest of the filtering, which is exactly the code path under test.
func torznabHandler(
	packs []*pack,
	baseURL, apiKey string,
	magnets bool,
) http.HandlerFunc {
	items := make(map[*pack]string, len(packs))
	for _, p := range packs {
		var title bytes.Buffer
		if err := xml.EscapeText(&title, []byte(p.release)); err != nil {
			continue
		}
		raw := baseURL + "/torrents/" + url.PathEscape(p.release+".torrent")
		if magnets {
			// resolveTorrentSource keys its magnet arm on the URI scheme, so a
			// magnet feed is just a different enclosure string.
			raw = p.magnet
		}
		// PathEscape leaves "&" alone (it is legal in a path), so a release
		// named "Feathers & Flesh" needs the XML escape as much as a magnet.
		var esc bytes.Buffer
		if err := xml.EscapeText(&esc, []byte(raw)); err != nil {
			continue
		}
		link := esc.String()
		items[p] = fmt.Sprintf(`  <item>
    <title>%[1]s</title>
    <guid>faketracker-%[1]s</guid>
    <link>%[2]s</link>
    <pubDate>%[3]s</pubDate>
    <size>%[4]d</size>
    <enclosure url="%[2]s" length="%[4]d" type="application/x-bittorrent"/>
    <torznab:attr name="category" value="%[5]s"/>
    <torznab:attr name="seeders" value="5"/>
    <torznab:attr name="peers" value="5"/>
  </item>
`, title.String(), link, time.Now().UTC().Format(time.RFC1123Z), p.size, p.category)
	}

	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("apikey") != apiKey {
			http.Error(w, "bad apikey", http.StatusUnauthorized)
			return
		}
		switch mode := r.URL.Query().Get("t"); mode {
		case "caps":
			writeXML(w, r, capsXML)
		case "search", "tvsearch", "movie":
			var feed strings.Builder
			feed.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
			feed.WriteString(
				`<rss version="2.0" xmlns:torznab="http://torznab.com/schemas/2015/feed">` + "\n<channel>\n",
			)
			for _, p := range packs {
				if inCategories(p.category, r.URL.Query().Get("cat")) {
					feed.WriteString(items[p])
				}
			}
			feed.WriteString("</channel>\n</rss>\n")
			writeXML(w, r, feed.String())
		default:
			http.Error(w, "unsupported t="+mode, http.StatusBadRequest)
		}
	}
}

// inCategories mirrors a real tracker's cat= handling: no filter matches all,
// a parent id (3000) matches its subcategories (3030), an exact id itself.
func inCategories(cat, filter string) bool {
	if filter == "" {
		return true
	}
	for c := range strings.SplitSeq(filter, ",") {
		c = strings.TrimSpace(c)
		if c == cat || (strings.HasSuffix(c, "000") && c[:1] == cat[:1]) {
			return true
		}
	}
	return false
}

func writeXML(w http.ResponseWriter, r *http.Request, body string) {
	w.Header().Set("Content-Type", "application/xml")
	if _, err := fmt.Fprint(w, body); err != nil {
		slog.DebugContext(r.Context(), "xml write", "err", err)
	}
}

// ---- address helpers ----

// hostAddr is the host:port the tracker advertises in its announce URLs and
// feed links. A listener on every interface advertises this machine's own
// non-loopback address rather than 127.0.0.1, which the builtin engine
// refuses to announce to.
func hostAddr(a net.Addr) (string, error) {
	t := a.(*net.TCPAddr)
	if t.IP == nil || t.IP.IsUnspecified() {
		ip, err := nettest.AdvertiseIP()
		if err != nil {
			return "", fmt.Errorf(
				"pick an address to advertise (pass -listen host:port): %w",
				err,
			)
		}
		return net.JoinHostPort(ip.String(), strconv.Itoa(t.Port)), nil
	}
	return t.String(), nil
}

func hostOnly(hostPort string) string {
	h, _, _ := net.SplitHostPort(hostPort)
	return h
}

func portOnly(hostPort string) string {
	_, p, _ := net.SplitHostPort(hostPort)
	return p
}
