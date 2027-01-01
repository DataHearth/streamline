package metadata

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"golang.org/x/time/rate"

	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/testutil/configtest"
)

type mbRoundTripper func(*http.Request) (*http.Response, error)

func (rt mbRoundTripper) RoundTrip(
	r *http.Request,
) (*http.Response, error) {
	return rt(r)
}

func jsonResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

var _ = DescribeTable("mapAlbumType", Label("unit", "metadata"),
	func(primary string, secondary []string, want AlbumType) {
		Expect(mapAlbumType(mbReleaseGroup{
			PrimaryType: primary, SecondaryTypes: secondary,
		})).To(Equal(want))
	},
	Entry("a plain album", "Album", nil, AlbumTypeAlbum),
	Entry("a live album", "Album", []string{"Live"}, AlbumTypeLive),
	Entry("a compilation", "Album", []string{"Compilation"}, AlbumTypeCompilation),
	Entry("a remix album", "Album", []string{"Remix"}, AlbumTypeOther),
	Entry("a DJ mix", "Album", []string{"DJ-mix"}, AlbumTypeOther),
	Entry("a mixtape", "Album", []string{"Mixtape/Street"}, AlbumTypeOther),
	Entry("a demo EP", "EP", []string{"Demo"}, AlbumTypeOther),
)

var _ = Describe("MusicBrainz provider", Label("unit", "metadata"), func() {
	var (
		mb  *MusicBrainz
		ctx context.Context
	)

	BeforeEach(func() {
		ctx = context.Background()
		mb = NewMusicBrainz()
		mb.limiter = newMBLimiter(0, 0)
	})

	It("sends requests to a configured mirror", func() {
		configtest.Setup(map[string]any{
			"metadata": map[string]any{"musicbrainz_url": "http://mb.lan:5000/"},
		})
		mb = NewMusicBrainz()
		mb.limiter = newMBLimiter(0, 0)
		var got string
		mb.client.Transport = mbRoundTripper(
			func(r *http.Request) (*http.Response, error) {
				got = r.URL.Scheme + "://" + r.URL.Host + r.URL.Path
				return jsonResponse(200, `{"artists":[]}`), nil
			},
		)
		_, err := mb.SearchArtists(ctx, "nirvana")
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(Equal("http://mb.lan:5000/ws/2/artist"))
	})

	Describe("a merged entity's redirect", func() {
		redirect := func(location string) *http.Response {
			r := jsonResponse(301, `{}`)
			r.Header.Set("Location", location)
			return r
		}

		It("is followed on the configured server, whatever host it names", func() {
			configtest.Setup(map[string]any{
				"metadata": map[string]any{"musicbrainz_url": "http://mb.lan:5000"},
			})
			mb = NewMusicBrainz()
			mb.limiter = newMBLimiter(0, 0)
			var asked []string
			mb.client.Transport = mbRoundTripper(
				func(r *http.Request) (*http.Response, error) {
					asked = append(asked, r.URL.Host+r.URL.Path+"?"+r.URL.RawQuery)
					if r.URL.Path == "/ws/2/release/rel-old" {
						return redirect(
							"http://localhost:5000/ws/2/release/rel-new?fmt=json",
						), nil
					}
					return jsonResponse(200, `{"id":"rel-new"}`), nil
				},
			)
			id, err := mb.ResolveRelease(ctx, "rel-old")
			Expect(err).NotTo(HaveOccurred())
			Expect(id).To(Equal("rel-new"))
			Expect(asked).To(Equal([]string{
				"mb.lan:5000/ws/2/release/rel-old?fmt=json",
				"mb.lan:5000/ws/2/release/rel-new?fmt=json",
			}))
		})

		It("gives up on a chain of them", func() {
			calls := 0
			mb.client.Transport = mbRoundTripper(
				func(r *http.Request) (*http.Response, error) {
					calls++
					return redirect(
						fmt.Sprintf("/ws/2/release/rel-%d", calls),
					), nil
				},
			)
			_, err := mb.ResolveRelease(ctx, "rel-0")
			Expect(err).To(HaveOccurred())
			Expect(calls).To(Equal(maxMBRedirects + 1))
		})

		It("is an error when it leaves the web service", func() {
			mb.client.Transport = mbRoundTripper(
				func(*http.Request) (*http.Response, error) {
					return redirect("https://example.org/login"), nil
				},
			)
			_, err := mb.ResolveRelease(ctx, "rel-0")
			Expect(err).To(HaveOccurred())
			Expect(err).NotTo(MatchError(ErrNotFound))
		})
	})

	DescribeTable(
		"paces calls by the configured interval, background at twice it",
		func(raw string, limit rate.Limit, gap time.Duration) {
			configtest.Setup(map[string]any{
				"metadata": map[string]any{"musicbrainz_interval": raw},
			})
			l := NewMusicBrainz().limiter
			Expect(l.lim.Limit()).To(Equal(limit))
			Expect(l.gap).To(Equal(gap))
		},
		Entry("musicbrainz.org", "1s", rate.Every(time.Second), 2*time.Second),
		Entry(
			"a mirror",
			"250ms",
			rate.Every(250*time.Millisecond),
			500*time.Millisecond,
		),
		Entry("a mirror without a limit", "0s", rate.Inf, time.Duration(0)),
	)

	Describe("SearchArtists", func() {
		It("maps search hits and sends the mandatory User-Agent", func() {
			var gotUA, gotPath string
			mb.client.Transport = mbRoundTripper(
				func(r *http.Request) (*http.Response, error) {
					gotUA = r.Header.Get("User-Agent")
					gotPath = r.URL.Path
					return jsonResponse(
						200,
						`{"artists":[{"id":"5b11f4ce-a62d-471e-81fc-a69a8278c7da","name":"Nirvana","sort-name":"Nirvana","disambiguation":"90s US grunge band","score":100}]}`,
					), nil
				},
			)
			res, err := mb.SearchArtists(ctx, "nirvana")
			Expect(err).NotTo(HaveOccurred())
			Expect(res).To(HaveLen(1))
			Expect(res[0].MBID).To(Equal("5b11f4ce-a62d-471e-81fc-a69a8278c7da"))
			Expect(res[0].Name).To(Equal("Nirvana"))
			Expect(gotUA).To(ContainSubstring("streamline/"))
			Expect(gotPath).To(Equal("/ws/2/artist"))
		})

		It("fails on a non-200", func() {
			mb.client.Transport = mbRoundTripper(
				func(*http.Request) (*http.Response, error) {
					return jsonResponse(500, `{}`), nil
				},
			)
			_, err := mb.SearchArtists(ctx, "nirvana")
			Expect(err).To(HaveOccurred())
			Expect(err).NotTo(MatchError(ErrRateLimited))
		})

		It("maps a 503 to a rate-limit error carrying Retry-After", func() {
			mb.client.Transport = mbRoundTripper(
				func(*http.Request) (*http.Response, error) {
					resp := jsonResponse(503, `{}`)
					resp.Header.Set("Retry-After", "7")
					return resp, nil
				},
			)
			_, err := mb.SearchArtists(ctx, "nirvana")
			Expect(err).To(MatchError(ErrRateLimited))
			var limited *RateLimitedError
			Expect(errors.As(err, &limited)).To(BeTrue())
			Expect(limited.RetryAfter).To(Equal(7 * time.Second))
		})

		It("waits a minute when a 503 names only a rate-limit zone", func() {
			mb.client.Transport = mbRoundTripper(
				func(*http.Request) (*http.Response, error) {
					resp := jsonResponse(503, `{}`)
					resp.Header.Set("X-RateLimit-Zone", "global")
					return resp, nil
				},
			)
			_, err := mb.SearchArtists(ctx, "nirvana")
			var limited *RateLimitedError
			Expect(errors.As(err, &limited)).To(BeTrue())
			Expect(limited.RetryAfter).To(Equal(time.Minute))
		})

		It("reports a 503 naming no limit as unavailable and holds nothing", func() {
			calls := 0
			mb.client.Transport = mbRoundTripper(
				func(*http.Request) (*http.Response, error) {
					calls++
					if calls == 1 {
						return jsonResponse(503, `{}`), nil
					}
					return jsonResponse(200, `{}`), nil
				},
			)
			var out struct{}
			err := mb.get(ctx, "/artist", url.Values{}, &out)
			Expect(err).To(MatchError(ErrUnavailable))
			Expect(err).NotTo(MatchError(ErrRateLimited))

			Expect(
				mb.get(Background(ctx), "/artist", url.Values{}, &out),
			).To(Succeed())
		})

		It("waits a minute when a 503 names a zero Retry-After", func() {
			mb.client.Transport = mbRoundTripper(
				func(*http.Request) (*http.Response, error) {
					resp := jsonResponse(503, `{}`)
					resp.Header.Set("Retry-After", "0")
					return resp, nil
				},
			)
			_, err := mb.SearchArtists(ctx, "nirvana")
			var limited *RateLimitedError
			Expect(errors.As(err, &limited)).To(BeTrue())
			Expect(limited.RetryAfter).To(Equal(time.Minute))
		})

		It(
			"holds prefetch and background calls after a 503, not interactive ones",
			func() {
				calls := 0
				mb.client.Transport = mbRoundTripper(
					func(*http.Request) (*http.Response, error) {
						calls++
						if calls == 1 {
							resp := jsonResponse(503, `{}`)
							resp.Header.Set("Retry-After", "7")
							return resp, nil
						}
						return jsonResponse(200, `{}`), nil
					},
				)
				var out struct{}
				Expect(
					mb.get(ctx, "/artist", url.Values{}, &out),
				).To(MatchError(ErrRateLimited))

				for _, low := range []context.Context{Prefetch(ctx), Background(ctx)} {
					err := mb.get(low, "/artist", url.Values{}, &out)
					var limited *RateLimitedError
					Expect(errors.As(err, &limited)).To(BeTrue())
					Expect(
						limited.RetryAfter,
					).To(BeNumerically("~", 7*time.Second, time.Second))
				}
				Expect(calls).To(Equal(1))

				Expect(mb.get(ctx, "/artist", url.Values{}, &out)).To(Succeed())
				Expect(calls).To(Equal(2))
			},
		)

		It("reads type, area, start year and the most voted real genre", func() {
			genreCalls := 0
			mb.client.Transport = mbRoundTripper(
				func(r *http.Request) (*http.Response, error) {
					if r.URL.Path == "/ws/2/genre/all" {
						genreCalls++
						Expect(r.URL.Query().Get("fmt")).To(Equal("txt"))
						return &http.Response{
							StatusCode: 200,
							Body: io.NopCloser(
								strings.NewReader("rock\nalternative rock\n"),
							),
						}, nil
					}
					return jsonResponse(
						200,
						`{"artists":[{"id":"a1","name":"Nirvana","sort-name":"Nirvana","score":100,"type":"Group","begin-area":{"name":"Aberdeen"},"area":{"name":"United States"},"life-span":{"begin":"1987-01"},"tags":[{"name":"seen live","count":9},{"name":"rock","count":8},{"name":"alternative rock","count":5}]}]}`,
					), nil
				},
			)
			res, err := mb.SearchArtists(ctx, "nirvana")
			Expect(err).NotTo(HaveOccurred())
			Expect(res).To(HaveLen(1))
			Expect(res[0].Type).To(Equal("group"))
			Expect(res[0].Area).To(Equal("Aberdeen, United States"))
			Expect(res[0].Since).To(Equal(uint16(1987)))
			Expect(res[0].Genre).To(Equal("Rock"))

			_, err = mb.SearchArtists(ctx, "nirvana")
			Expect(err).NotTo(HaveOccurred())
			Expect(genreCalls).To(Equal(1), "the genre list is cached")
		})

		It("still answers when the genre list cannot be fetched", func() {
			mb.client.Transport = mbRoundTripper(
				func(r *http.Request) (*http.Response, error) {
					if r.URL.Path == "/ws/2/genre/all" {
						return jsonResponse(500, `{}`), nil
					}
					return jsonResponse(
						200,
						`{"artists":[{"id":"a1","name":"X","tags":[{"name":"rock","count":1}]}]}`,
					), nil
				},
			)
			res, err := mb.SearchArtists(ctx, "x")
			Expect(err).NotTo(HaveOccurred())
			Expect(res[0].Genre).To(BeEmpty())
		})

		It("leaves the type empty for a character or an unstated type", func() {
			mb.client.Transport = mbRoundTripper(
				func(*http.Request) (*http.Response, error) {
					return jsonResponse(
						200,
						`{"artists":[{"id":"a1","name":"Mario","type":"Character"},{"id":"a2","name":"Bjork","type":"Person"},{"id":"a3","name":"LSO","type":"Orchestra"},{"id":"a4","name":"?"}]}`,
					), nil
				},
			)
			res, err := mb.SearchArtists(ctx, "x")
			Expect(err).NotTo(HaveOccurred())
			kinds := []string{res[0].Type, res[1].Type, res[2].Type, res[3].Type}
			Expect(kinds).To(Equal([]string{"", "person", "group", ""}))
		})
	})

	Describe("GetArtist", func() {
		const artistJSON = `{"id":"mbid-1","name":"Nirvana","sort-name":"Nirvana","type":"Group",
			"begin-area":{"name":"Aberdeen"},"area":{"name":"United States"},
			"life-span":{"begin":"1987-01-01"},
			"genres":[{"name":"grunge","count":3},{"name":"rock","count":9}],
			"aliases":[{"name":"Nirvāna","type":"Artist name"},{"name":"Nirvanna","type":"Search hint"},
				{"name":"nirvana","type":"Artist name"},{"name":"Kurt's Band","type":"Legal name"}],
			"relations":[
				{"type":"member of band","direction":"backward","begin":"1987","end":"1994","ended":true,"attributes":["original","guitar","lead vocals"],"artist":{"id":"m-kurt","name":"Kurt Cobain"}},
				{"type":"member of band","direction":"backward","begin":"1990","ended":false,"attributes":["additional","drums"],"artist":{"id":"m-dave","name":"Dave Grohl"}},
				{"type":"member of band","direction":"backward","begin":"1985","end":"1986","ended":true,"attributes":["vocals"],"artist":{"id":"m-kurt","name":"Kurt Cobain"}},
				{"type":"member of band","direction":"backward","begin":"1990","end":"1991","ended":true,"attributes":["percussion"],"artist":{"id":"m-dave","name":"Dave Grohl"}},
				{"type":"member of band","direction":"forward","artist":{"id":"other","name":"Other Band"}},
				{"type":"wikidata","url":{"resource":"https://www.wikidata.org/wiki/Q11649"}},
				{"type":"streaming","url":{"resource":"https://www.deezer.com/en/artist/415"}}
			]}`

		It(
			"merges the artist lookup with the paginated release-group browse",
			func() {
				var calls []string
				var gotInc, gotStatus string
				mb.client.Transport = mbRoundTripper(
					func(r *http.Request) (*http.Response, error) {
						calls = append(calls, r.URL.Path)
						if r.URL.Path == "/ws/2/artist/mbid-1" {
							gotInc = r.URL.Query().Get("inc")
							return jsonResponse(200, artistJSON), nil
						}
						gotStatus = r.URL.Query().Get("release-group-status")
						return jsonResponse(
							200,
							`{"release-group-count":1,"release-groups":[{"id":"rg-1","title":"Nevermind","primary-type":"Album","first-release-date":"1991-09-24"}]}`,
						), nil
					},
				)
				a, err := mb.GetArtist(ctx, "mbid-1")
				Expect(err).NotTo(HaveOccurred())
				Expect(gotInc).To(Equal("genres+artist-rels+url-rels+aliases"))
				Expect(a.ReleaseGroups).To(HaveLen(1))
				Expect(a.ReleaseGroups[0].Type).To(Equal(AlbumTypeAlbum))
				Expect(a.ReleaseGroups[0].ReleaseDate.Year()).To(Equal(1991))
				Expect(calls).To(ContainElement("/ws/2/release-group"))
				Expect(gotStatus).To(Equal("website-default"))

				Expect(a.Type).To(Equal("group"))
				Expect(a.Origin).To(Equal("Aberdeen, United States"))
				Expect(a.Since).To(Equal(uint16(1987)))
				Expect(a.Genre).To(Equal("Rock"))
				Expect(a.Genres).To(Equal([]string{"Rock", "Grunge"}))
				Expect(a.DeezerID).To(Equal(uint32(415)))
				Expect(a.WikidataID).To(Equal("Q11649"))
				Expect(a.Aliases).To(Equal([]string{"Nirvāna", "Kurt's Band"}))
			},
		)

		It(
			"reads the members of a band, dropping the original/additional flags",
			func() {
				mb.client.Transport = mbRoundTripper(
					func(r *http.Request) (*http.Response, error) {
						if r.URL.Path == "/ws/2/artist/mbid-1" {
							return jsonResponse(200, artistJSON), nil
						}
						return jsonResponse(
							200,
							`{"release-group-count":0,"release-groups":[]}`,
						), nil
					},
				)
				a, err := mb.GetArtist(ctx, "mbid-1")
				Expect(err).NotTo(HaveOccurred())
				Expect(a.Members).To(Equal([]ArtistMemberInfo{
					{
						Name: "Kurt Cobain", MBID: "m-kurt",
						Instruments: []string{"guitar", "lead vocals", "vocals"},
						FromYear:    1985, ToYear: 1994, Ended: true,
					},
					{
						Name: "Dave Grohl", MBID: "m-dave",
						Instruments: []string{"drums", "percussion"}, FromYear: 1990,
					},
				}))
			},
		)

		It("pages through the release groups", func() {
			var offsets []string
			mb.client.Transport = mbRoundTripper(
				func(r *http.Request) (*http.Response, error) {
					if r.URL.Path == "/ws/2/artist/mbid-1" {
						return jsonResponse(200, `{"id":"mbid-1","name":"X"}`), nil
					}
					offsets = append(offsets, r.URL.Query().Get("offset"))
					if r.URL.Query().Get("offset") == "0" {
						return jsonResponse(
							200,
							`{"release-group-count":3,"release-groups":[{"id":"a","title":"A"},{"id":"b","title":"B"}]}`,
						), nil
					}
					return jsonResponse(
						200,
						`{"release-group-count":3,"release-groups":[{"id":"c","title":"C"}]}`,
					), nil
				},
			)
			a, err := mb.GetArtist(ctx, "mbid-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(a.ReleaseGroups).To(HaveLen(3))
			Expect(offsets).To(Equal([]string{"0", "2"}))
		})

		It("reports a missing artist as ErrNotFound", func() {
			mb.client.Transport = mbRoundTripper(
				func(*http.Request) (*http.Response, error) {
					return jsonResponse(404, `{}`), nil
				},
			)
			_, err := mb.GetArtist(ctx, "mbid-1")
			Expect(err).To(MatchError(ErrNotFound))
		})
	})

	Describe("ArtistArt", func() {
		It("reads the Deezer link and Commons image off the url-rels alone", func() {
			var calls []string
			var gotInc string
			mb.client.Transport = mbRoundTripper(
				func(r *http.Request) (*http.Response, error) {
					calls = append(calls, r.URL.Path)
					gotInc = r.URL.Query().Get("inc")
					return jsonResponse(
						200,
						`{"id":"mbid-1","name":"Nirvana","relations":[
						{"type":"image","url":{"resource":"https://commons.wikimedia.org/wiki/File:Nirvana_around_1992.jpg"}},
						{"type":"wikidata","url":{"resource":"https://www.wikidata.org/wiki/Q11649"}},
						{"type":"streaming","url":{"resource":"https://www.deezer.com/artist/415"}}
					]}`,
					), nil
				},
			)
			art, err := mb.ArtistArt(ctx, "mbid-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(art).To(Equal(ArtistArt{
				DeezerID: 415,
				ImageURL: "https://commons.wikimedia.org/wiki/Special:FilePath/" +
					"Nirvana_around_1992.jpg?width=500",
			}))
			Expect(gotInc).To(Equal("url-rels"))
			Expect(calls).To(Equal([]string{"/ws/2/artist/mbid-1"}))
		})

		It("ignores an image hosted anywhere but Commons", func() {
			mb.client.Transport = mbRoundTripper(
				func(*http.Request) (*http.Response, error) {
					return jsonResponse(200, `{"id":"mbid-1","name":"X","relations":[
						{"type":"image","url":{"resource":"https://example.com/x.jpg"}}
					]}`), nil
				},
			)
			art, err := mb.ArtistArt(ctx, "mbid-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(art).To(BeZero())
		})
	})

	Describe("DeezerArtistShared", func() {
		It("reports a page two artists link, and remembers the answer", func() {
			var calls int
			var gotResource string
			mb.client.Transport = mbRoundTripper(
				func(r *http.Request) (*http.Response, error) {
					calls++
					gotResource = r.URL.Query().Get("resource")
					return jsonResponse(
						200,
						`{"resource":"https://www.deezer.com/artist/415","relations":[
						{"type":"streaming","artist":{"id":"grunge","name":"Nirvana"}},
						{"type":"streaming","artist":{"id":"uk-60s","name":"Nirvana"}}
					]}`,
					), nil
				},
			)
			shared, err := mb.DeezerArtistShared(ctx, 415)
			Expect(err).NotTo(HaveOccurred())
			Expect(shared).To(BeTrue())
			Expect(gotResource).To(Equal("https://www.deezer.com/artist/415"))

			shared, err = mb.DeezerArtistShared(ctx, 415)
			Expect(err).NotTo(HaveOccurred())
			Expect(shared).To(BeTrue())
			Expect(calls).To(Equal(1))
		})

		It("counts one artist linking the page twice as one", func() {
			mb.client.Transport = mbRoundTripper(
				func(*http.Request) (*http.Response, error) {
					return jsonResponse(200, `{"relations":[
						{"type":"streaming","artist":{"id":"a","name":"A"}},
						{"type":"free streaming","artist":{"id":"a","name":"A"}}
					]}`), nil
				},
			)
			Expect(mb.DeezerArtistShared(ctx, 1)).To(BeFalse())
		})

		It("reads a page MusicBrainz does not know as not shared", func() {
			mb.client.Transport = mbRoundTripper(
				func(*http.Request) (*http.Response, error) {
					return jsonResponse(404, `{}`), nil
				},
			)
			Expect(mb.DeezerArtistShared(ctx, 1)).To(BeFalse())
		})
	})

	Describe("GetReleaseGroup", func() {
		const heavyRelease = `{"id":"rel-1","status":"Official","date":"1991-09-24","barcode":"0720642442524","country":"US",
			"label-info":[{"catalog-number":"DGCD-24425","label":{"name":"DGC"}}],
			"relations":[
				{"type":"producer","target-type":"artist","artist":{"id":"a-butch","name":"Butch Vig"}},
				{"type":"design/illustration","target-type":"artist","artist":{"id":"a-rob","name":"Robert Fisher"}},
				{"type":"producer","target-type":"artist","artist":{"id":"a-butch","name":"Butch Vig"}}
			],
			"media":[
				{"position":1,"title":"","format":"CD","tracks":[
					{"position":1,"title":"Smells Like Teen Spirit","length":301000,
					 "artist-credit":[{"name":"Nirvana","joinphrase":" feat. ","artist":{"id":"a-n","name":"Nirvana"}},{"name":"A Guest","joinphrase":"","artist":{"id":"a-g","name":"A Guest"}}],
					 "recording":{"id":"rec-1","relations":[
						{"type":"instrument","target-type":"artist","attributes":["guitar"],"artist":{"id":"a-kurt","name":"Kurt Cobain"}},
						{"type":"vocal","target-type":"artist","attributes":["lead vocals"],"artist":{"id":"a-kurt","name":"Kurt Cobain"}},
						{"type":"recording","target-type":"place","place":{"name":"Sound City"}},
						{"type":"performance","target-type":"work","work":{"relations":[
							{"type":"writer","target-type":"artist","artist":{"id":"a-kurt","name":"Kurt Cobain"}},
							{"type":"lyricist","target-type":"artist","artist":{"id":"a-kurt","name":"Kurt Cobain"}},
							{"type":"composer","target-type":"artist","artist":{"id":"a-krist","name":"Krist Novoselic"}},
							{"type":"orchestrator","target-type":"artist","artist":{"id":"a-orc","name":"An Orchestrator"}}]}},
						{"type":"conductor","target-type":"artist","artist":{"id":"a-cond","name":"A Conductor"}},
						{"type":"mix","target-type":"artist","artist":{"id":"a-andy","name":"Andy Wallace"}},
						{"type":"mix","target-type":"artist","artist":{"id":"a-andy","name":"Andy Wallace"}}]}},
					{"position":2,"title":"In Bloom (Bonus Track)","length":254000,"recording":{"id":"rec-2"}}]},
				{"position":2,"title":"Bonus disc","format":"CD","tracks":[
					{"position":1,"title":"Curse","recording":{"id":"rec-3"}}]}]}`

		const releaseGroupJSON = `{"id":"rg-1","title":"Nevermind","primary-type":"Album","first-release-date":"1991-09",
			"genres":[{"name":"alternative rock","count":4},{"name":"grunge","count":9}],
			"aliases":[{"name":"Never Mind"},{"name":"nevermind"}],
			"artist-credit":[{"name":"Nirvana","artist":{"id":"a-n","name":"Nirvana"}}],"releases":[
			{"id":"rel-2","title":"Nevermind","status":"Official","date":"1992-01-01","media":[{"format":"12\" Vinyl"},{"format":"Digital Media"}]},
			{"id":"rel-1","status":"Official","date":"1991-09-24","media":[{"format":"CD"}]},
			{"id":"rel-0","title":"Nebamaindo","status":"Bootleg","date":"1991-01-01","media":[{"format":"Cassette"}]}]}`

		serve := func(release func(inc string) *http.Response) *[]string {
			var incs []string
			mb.client.Transport = mbRoundTripper(
				func(r *http.Request) (*http.Response, error) {
					switch r.URL.Path {
					case "/ws/2/release-group/rg-1":
						Expect(
							r.URL.Query().Get("inc"),
						).To(Equal("releases+media+artist-credits+genres+aliases"))
						return jsonResponse(200, releaseGroupJSON), nil
					case "/ws/2/release/rel-1":
						inc := r.URL.Query().Get("inc")
						incs = append(incs, inc)
						return release(inc), nil
					}
					return jsonResponse(404, `{}`), nil
				},
			)
			return &incs
		}

		Context("filling track aliases", func() {
			type aliasRelease struct {
				id, title, status, date, script, track, recording string
			}
			releaseJSON := func(r aliasRelease, tracks bool) string {
				media := `{"position":1,"format":"Digital Media","track-count":1}`
				if tracks {
					media = `{"position":1,"format":"Digital Media","tracks":[{"id":"t-` + r.id +
						`","position":1,"title":"` + r.track + `","recording":{"id":"` + r.recording + `"}}]}`
				}
				return `{"id":"` + r.id + `","title":"` + r.title + `","status":"` + r.status +
					`","date":"` + r.date + `","text-representation":{"script":"` + r.script +
					`"},"media":[` + media + `]}`
			}
			serveAliases := func(browse func(*http.Request) *http.Response, rels ...aliasRelease) *[]url.Values {
				var browses []url.Values
				list := func(tracks bool) string {
					rows := make([]string, len(rels))
					for i, r := range rels {
						rows[i] = releaseJSON(r, tracks)
					}
					return strings.Join(rows, ",")
				}
				mb.client.Transport = mbRoundTripper(
					func(r *http.Request) (*http.Response, error) {
						switch r.URL.Path {
						case "/ws/2/release-group/rg-1":
							return jsonResponse(
								200,
								`{"id":"rg-1","title":"Сказка","releases":[`+list(
									false,
								)+`]}`,
							), nil
						case "/ws/2/release/" + rels[0].id:
							return jsonResponse(200, releaseJSON(rels[0], true)), nil
						case "/ws/2/release":
							browses = append(browses, r.URL.Query())
							if browse != nil {
								return browse(r), nil
							}
							return jsonResponse(
								200,
								fmt.Sprintf(`{"release-count":%d,"releases":[%s]}`,
									len(rels), list(true)),
							), nil
						}
						return jsonResponse(404, `{}`), nil
					},
				)
				return &browses
			}
			followed := aliasRelease{
				"rel-1",
				"Сказка",
				"Official",
				"2018",
				"Cyrl",
				"Привет",
				"rec-1",
			}

			It(
				"reads the title a pseudo-release gives the followed recording",
				func() {
					browses := serveAliases(
						nil,
						followed,
						aliasRelease{
							"rel-9",
							"Skazka",
							"Pseudo-Release",
							"",
							"Latn",
							"Privet",
							"rec-1",
						},
					)

					rg, err := mb.GetReleaseGroup(ctx, "rg-1")

					Expect(err).NotTo(HaveOccurred())
					Expect(rg.ReleaseMBID).To(Equal("rel-1"))
					Expect(rg.Tracks).To(HaveLen(1))
					Expect(rg.Tracks[0].Title).To(Equal("Привет"))
					Expect(rg.Tracks[0].Aliases).To(Equal([]string{"Privet"}))
					Expect(*browses).To(HaveLen(1))
					Expect((*browses)[0].Get("release-group")).To(Equal("rg-1"))
					Expect((*browses)[0].Get("inc")).To(Equal("recordings"))
				},
			)

			It(
				"finds the release sharing the recording behind others of the same title",
				func() {
					serveAliases(
						nil,
						followed,
						aliasRelease{
							"rel-2",
							"Skazka",
							"Official",
							"2019",
							"Latn",
							"Privyet",
							"rec-2",
						},
						aliasRelease{
							"rel-3",
							"Skazka",
							"Official",
							"2019",
							"Latn",
							"Privyet",
							"rec-3",
						},
						aliasRelease{
							"rel-9",
							"Skazka",
							"Pseudo-Release",
							"",
							"Latn",
							"Privet",
							"rec-1",
						},
					)

					rg, err := mb.GetReleaseGroup(ctx, "rg-1")

					Expect(err).NotTo(HaveOccurred())
					Expect(rg.Tracks[0].Aliases).To(Equal([]string{"Privet"}))
				},
			)

			It(
				"reads an official release in a script when the followed one names none",
				func() {
					serveAliases(
						nil,
						aliasRelease{
							"rel-1",
							"リベリオン",
							"Official",
							"2018",
							"",
							"リベリオン",
							"rec-1",
						},
						aliasRelease{
							"rel-2",
							"Rebellion",
							"Official",
							"2019",
							"Latn",
							"Rebellion",
							"rec-1",
						},
					)

					rg, err := mb.GetReleaseGroup(ctx, "rg-1")

					Expect(err).NotTo(HaveOccurred())
					Expect(rg.Tracks[0].Aliases).To(Equal([]string{"Rebellion"}))
				},
			)

			It("spends no browse on a group in one script", func() {
				browses := serveAliases(
					nil,
					followed,
					aliasRelease{
						"rel-2",
						"Сказка",
						"Official",
						"2019",
						"Cyrl",
						"Привет",
						"rec-1",
					},
				)

				rg, err := mb.GetReleaseGroup(ctx, "rg-1")

				Expect(err).NotTo(HaveOccurred())
				Expect(rg.Tracks[0].Aliases).To(BeEmpty())
				Expect(*browses).To(BeEmpty())
			})

			It(
				"leaves the tracks without aliases when the releases cannot be read",
				func() {
					serveAliases(
						func(*http.Request) *http.Response { return jsonResponse(500, `{}`) },
						followed,
						aliasRelease{
							"rel-9",
							"Skazka",
							"Pseudo-Release",
							"",
							"Latn",
							"Privet",
							"rec-1",
						},
					)

					rg, err := mb.GetReleaseGroup(ctx, "rg-1")

					Expect(err).NotTo(HaveOccurred())
					Expect(rg.Tracks[0].Aliases).To(BeEmpty())
				},
			)

			It("fails on a rate limit", func() {
				serveAliases(func(*http.Request) *http.Response {
					resp := jsonResponse(503, `{}`)
					resp.Header.Set("Retry-After", "7")
					return resp
				}, followed, aliasRelease{"rel-9", "Skazka", "Pseudo-Release", "", "Latn", "Privet", "rec-1"})

				_, err := mb.GetReleaseGroup(ctx, "rg-1")

				Expect(err).To(MatchError(ErrRateLimited))
			})
		})

		It("lists the editions oldest first, leaving out what has no audio", func() {
			mb.client.Transport = mbRoundTripper(
				func(*http.Request) (*http.Response, error) {
					return jsonResponse(
						200,
						`{"release-count":3,"releases":[
						{"id":"rel-2","title":"Nevermind","disambiguation":"clean","status":"Official","date":"1992",
						 "country":"US","cover-art-archive":{"front":true},
						 "label-info":[{"label":{"name":"DGC"}}],
						 "media":[
						 {"position":1,"format":"CD","track-count":1,"tracks":[
						  {"id":"t-1","position":1,"title":"Breed","length":183400,"recording":{"id":"rec-1"}}]},
						 {"position":2,"format":"DVD","track-count":1,"tracks":[
						  {"id":"t-2","position":1,"title":"Breed (video)","recording":{"id":"rec-2"}}]},
						 {"position":3,"format":"CD","track-count":1,"tracks":[
						  {"id":"t-3","position":1,"title":"Polly","recording":{"id":"rec-3"}}]}]},
						{"id":"rel-3","status":"Official","date":"1990","media":[{"format":"DVD","track-count":4}]},
						{"id":"rel-1","status":"Bootleg","date":"1991-09-24",
						 "media":[{"format":"Cassette","track-count":6}]}]}`,
					), nil
				},
			)

			editions, err := mb.ReleaseGroupEditions(ctx, "rg-1")

			Expect(err).NotTo(HaveOccurred())
			Expect(editions).To(Equal([]ReleaseEdition{
				{
					MBID:    "rel-1",
					Date:    "1991-09-24",
					Formats: []string{"Cassette"},
					Tracks:  6,
					Discs:   1,
				},
				{
					MBID:           "rel-2",
					Title:          "Nevermind",
					Disambiguation: "clean",
					Date:           "1992",
					Country:        "US",
					Official:       true,
					Formats:        []string{"CD"},
					Tracks:         2,
					Discs:          2,
					Censored:       true,
					Label:          "DGC",
					FrontCover:     true,
					TrackList: []EditionTrack{
						{
							MBID: "rec-1", ReleaseTrackMBID: "t-1", Title: "Breed",
							Disc: 1, Position: 1, Duration: 183,
						},
						{
							MBID: "rec-3", ReleaseTrackMBID: "t-3", Title: "Polly",
							Disc: 3, Position: 1,
						},
					},
				},
			}))
		})

		It("is unavailable when MusicBrainz answers with its own failure", func() {
			mb.client.Transport = mbRoundTripper(
				func(*http.Request) (*http.Response, error) {
					return jsonResponse(500, `{}`), nil
				},
			)

			_, err := mb.ReleaseGroupEditions(ctx, "rg-1")

			Expect(err).To(MatchError(ErrUnavailable))
		})

		DescribeTable(
			"says which preference the automatic pick met",
			func(formats []string, country string, want EditionPick) {
				prefs := config.MusicEditionsConfig{
					Formats:   []string{"digital", "cd"},
					Countries: []string{"XW", "US"},
				}
				Expect(AutomaticPick(formats, country, prefs)).To(Equal(want))
			},
			Entry(
				"the first format",
				[]string{"Digital Media"},
				"XW",
				EditionFirstFormat,
			),
			Entry(
				"another listed format",
				[]string{"CD", "CD"},
				"XW",
				EditionFormat,
			),
			Entry("a listed country", []string{`12" Vinyl`}, "US", EditionCountry),
			Entry(
				"mixed formats",
				[]string{"CD", `12" Vinyl`},
				"FR",
				EditionEarliest,
			),
			Entry("nothing known", nil, "", EditionEarliest),
		)

		Context("with more releases than a lookup embeds", func() {
			releases := func(prefix string, n int, date string) string {
				rows := make([]string, n)
				for i := range rows {
					rows[i] = fmt.Sprintf(
						`{"id":"%s-%d","status":"Official","date":"%s","media":[{"format":"CD","track-count":10}]}`,
						prefix,
						i,
						date,
					)
				}
				return strings.Join(rows, ",")
			}
			serveBrowse := func(lookup int) *[]url.Values {
				var browses []url.Values
				mb.client.Transport = mbRoundTripper(
					func(r *http.Request) (*http.Response, error) {
						switch r.URL.Path {
						case "/ws/2/release-group/rg-1":
							return jsonResponse(
								200,
								`{"id":"rg-1","title":"X","releases":[`+
									releases("lookup", lookup, "2000-01-01")+`]}`,
							), nil
						case "/ws/2/release":
							browses = append(browses, r.URL.Query())
							if r.URL.Query().Get("offset") == "0" {
								return jsonResponse(
									200,
									`{"release-count":27,"releases":[`+
										releases("first", 20, "2000-01-01")+`]}`,
								), nil
							}
							return jsonResponse(
								200,
								`{"release-count":27,"releases":[`+
									releases("second", 7, "1999-01-01")+`]}`,
							), nil
						}
						return jsonResponse(200, `{"id":"second-0","media":[]}`), nil
					},
				)
				return &browses
			}

			It("lists every release, walking the browse pages", func() {
				browses := serveBrowse(25)

				editions, err := mb.ReleaseGroupEditions(ctx, "rg-1")

				Expect(err).NotTo(HaveOccurred())
				Expect(editions).To(HaveLen(27))
				Expect(editions[0].MBID).To(Equal("second-0"))
				Expect(*browses).To(HaveLen(2))
				Expect((*browses)[0].Get("release-group")).To(Equal("rg-1"))
				Expect((*browses)[0].Get("inc")).To(Equal("recordings+labels+media"))
				Expect((*browses)[1].Get("offset")).To(Equal("20"))
			})

			It("picks the canonical release among all of them", func() {
				serveBrowse(25)

				rg, err := mb.GetReleaseGroup(ctx, "rg-1")

				Expect(err).NotTo(HaveOccurred())
				Expect(rg.ReleaseMBID).To(Equal("second-0"))
			})

			It("follows a chosen edition only the browse lists", func() {
				serveBrowse(25)

				rg, err := mb.GetReleaseGroupEdition(ctx, "rg-1", "second-6")

				Expect(err).NotTo(HaveOccurred())
				Expect(rg.ReleaseMBID).To(Equal("second-6"))
			})

			It("spends no browse on a group the lookup holds whole", func() {
				browses := serveBrowse(24)

				_, err := mb.GetReleaseGroup(ctx, "rg-1")

				Expect(err).NotTo(HaveOccurred())
				Expect(*browses).To(BeEmpty())
			})

			It("fails rather than list part of the group", func() {
				mb.client.Transport = mbRoundTripper(
					func(r *http.Request) (*http.Response, error) {
						if r.URL.Path == "/ws/2/release" {
							return jsonResponse(503, `{}`), nil
						}
						return jsonResponse(
							200,
							`{"id":"rg-1","title":"X","releases":[`+
								releases("lookup", 25, "2000-01-01")+`]}`,
						), nil
					},
				)

				_, err := mb.ReleaseGroupEditions(ctx, "rg-1")

				Expect(err).To(MatchError(ErrUnavailable))
			})
		})

		Context("with an edition a person chose", func() {
			serveEdition := func(release *string) {
				mb.client.Transport = mbRoundTripper(
					func(r *http.Request) (*http.Response, error) {
						if r.URL.Path == "/ws/2/release-group/rg-1" {
							return jsonResponse(200, releaseGroupJSON), nil
						}
						*release = r.URL.Path
						return jsonResponse(200, heavyRelease), nil
					},
				)
			}

			It("follows it", func() {
				var release string
				serveEdition(&release)
				rg, err := mb.GetReleaseGroupEdition(ctx, "rg-1", "rel-2")
				Expect(err).NotTo(HaveOccurred())
				Expect(release).To(Equal("/ws/2/release/rel-2"))
				Expect(rg.ReleaseMBID).To(Equal("rel-2"))
				Expect(rg.EditionListed).To(BeTrue())
				Expect(rg.Canonical).To(Equal("rel-1"))
				Expect(rg.Editions).To(ContainElement(HaveField("MBID", "rel-1")))
			})

			It(
				"falls back to the canonical one when the group no longer lists it",
				func() {
					var release string
					serveEdition(&release)
					rg, err := mb.GetReleaseGroupEdition(ctx, "rg-1", "gone")
					Expect(err).NotTo(HaveOccurred())
					Expect(release).To(Equal("/ws/2/release/rel-1"))
					Expect(rg.ReleaseMBID).To(Equal("rel-1"))
					Expect(rg.EditionListed).To(BeFalse())
				},
			)
		})

		Describe("ReleaseGroupOf", func() {
			It("names the group a release is filed under", func() {
				serve(func(inc string) *http.Response {
					Expect(inc).To(Equal("release-groups"))
					return jsonResponse(
						200,
						`{"id":"rel-1","release-group":{"id":"rg-2","title":"Nevermind"}}`,
					)
				})
				id, title, err := mb.ReleaseGroupOf(ctx, "rel-1")
				Expect(err).NotTo(HaveOccurred())
				Expect(id).To(Equal("rg-2"))
				Expect(title).To(Equal("Nevermind"))
			})

			It("reports a deleted release as not found", func() {
				serve(func(string) *http.Response { return jsonResponse(404, `{}`) })
				_, _, err := mb.ReleaseGroupOf(ctx, "rel-1")
				Expect(err).To(MatchError(ErrNotFound))
			})
		})

		Describe("ResolveRelease", func() {
			It("answers the id a merged release now has", func() {
				serve(func(string) *http.Response {
					return jsonResponse(200, `{"id":"rel-new"}`)
				})
				id, err := mb.ResolveRelease(ctx, "rel-1")
				Expect(err).NotTo(HaveOccurred())
				Expect(id).To(Equal("rel-new"))
			})

			It("reports a deleted release as not found", func() {
				serve(func(string) *http.Response { return jsonResponse(404, `{}`) })
				_, err := mb.ResolveRelease(ctx, "rel-1")
				Expect(err).To(MatchError(ErrNotFound))
			})
		})

		It("picks the earliest official release and flattens its media", func() {
			serve(
				func(string) *http.Response { return jsonResponse(200, heavyRelease) },
			)
			rg, err := mb.GetReleaseGroup(ctx, "rg-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(rg.ReleaseMBID).To(Equal("rel-1"))
			Expect(rg.ArtistMBID).To(Equal("a-n"))
			Expect(rg.ArtistName).To(Equal("Nirvana"))
			Expect(rg.Tracks).To(HaveLen(3))
			Expect(rg.Tracks[0].Duration).To(Equal(uint32(301)))
			Expect(rg.Tracks[0].Disc).To(Equal(uint8(1)))
			Expect(rg.Tracks[2].Disc).To(Equal(uint8(2)))
		})

		It("leaves a video disc's chapters out of the tracks", func() {
			serve(func(string) *http.Response {
				return jsonResponse(200, `{"id":"rel-1","status":"Official","media":[
					{"position":1,"format":"CD","tracks":[
						{"position":1,"title":"Regret","length":121000,"recording":{"id":"rec-1"}}]},
					{"position":2,"format":"DVD","title":"Live Show DVD","tracks":[
						{"position":1,"title":"Intro","recording":{"id":"rec-2"}},
						{"position":2,"title":"Hail the Apocalypse","recording":{"id":"rec-3"}}]}]}`)
			})
			rg, err := mb.GetReleaseGroup(ctx, "rg-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(rg.Tracks).To(HaveLen(1))
			Expect(rg.Tracks[0].Title).To(Equal("Regret"))
		})

		It("takes the track's length, else its recording's", func() {
			serve(func(string) *http.Response {
				return jsonResponse(200, `{"id":"rel-1","status":"Official","media":[
					{"position":1,"format":"CD","tracks":[
						{"position":1,"title":"Mack the Knife","length":259000,
							"recording":{"id":"rec-1","length":206000}},
						{"position":2,"title":"Hello, Dolly!","recording":{"id":"rec-2","length":147000}},
						{"position":3,"title":"Untimed","recording":{"id":"rec-3"}}]}]}`)
			})
			rg, err := mb.GetReleaseGroup(ctx, "rg-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(rg.Tracks).To(HaveLen(3))
			Expect(rg.Tracks[0].Duration).To(Equal(uint32(259)))
			Expect(rg.Tracks[1].Duration).To(Equal(uint32(147)))
			Expect(rg.Tracks[2].Duration).To(BeZero())
		})

		It("keeps a video-only release's tracks", func() {
			serve(func(string) *http.Response {
				return jsonResponse(200, `{"id":"rel-1","status":"Official","media":[
					{"position":1,"format":"Blu-ray","tracks":[
						{"position":1,"title":"Intro","recording":{"id":"rec-2"}}]}]}`)
			})
			rg, err := mb.GetReleaseGroup(ctx, "rg-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(rg.Tracks).To(HaveLen(1))
		})

		It("asks the heavy relationship expansion first", func() {
			incs := serve(
				func(string) *http.Response { return jsonResponse(200, heavyRelease) },
			)
			_, err := mb.GetReleaseGroup(ctx, "rg-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(*incs).To(Equal([]string{
				"recordings+artist-credits+labels+artist-rels+recording-level-rels+work-rels+work-level-rels+place-rels",
			}))
		})

		It("reads the album facts: barcode, label, country and media", func() {
			serve(
				func(string) *http.Response { return jsonResponse(200, heavyRelease) },
			)
			rg, err := mb.GetReleaseGroup(ctx, "rg-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(rg.Barcode).To(Equal("0720642442524"))
			Expect(rg.Label).To(Equal("DGC"))
			Expect(rg.CatalogNumber).To(Equal("DGCD-24425"))
			Expect(rg.Country).To(Equal("US"))
			Expect(
				rg.Media,
			).To(Equal([]string{"cd", "vinyl", "digital", "cassette"}))
			Expect(rg.CreditsComplete).To(BeTrue())
		})

		It(
			"keeps both dates as MusicBrainz wrote them, and the genres most voted first",
			func() {
				serve(
					func(string) *http.Response { return jsonResponse(200, heavyRelease) },
				)
				rg, err := mb.GetReleaseGroup(ctx, "rg-1")
				Expect(err).NotTo(HaveOccurred())
				Expect(rg.OriginalDate).To(Equal("1991-09"))
				Expect(
					*rg.ReleaseDate,
				).To(Equal(time.Date(1991, 9, 1, 0, 0, 0, 0, time.UTC)))
				Expect(rg.EditionDate).To(Equal("1991-09-24"))
				Expect(rg.Genres).To(Equal([]string{"Grunge", "Alternative Rock"}))
			},
		)

		It("lists the group's aliases and its releases' other titles", func() {
			serve(
				func(string) *http.Response { return jsonResponse(200, heavyRelease) },
			)
			rg, err := mb.GetReleaseGroup(ctx, "rg-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(rg.Aliases).To(Equal([]string{"Never Mind", "Nebamaindo"}))
		})

		It("reads no edition date from a date MusicBrainz did not write", func() {
			serve(func(string) *http.Response {
				return jsonResponse(
					200,
					`{"id":"rel-1","date":"someday","media":[]}`,
				)
			})
			rg, err := mb.GetReleaseGroup(ctx, "rg-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(rg.EditionDate).To(BeEmpty())
		})

		It("drops a country that is not a region", func() {
			serve(func(string) *http.Response {
				return jsonResponse(200, `{"id":"rel-1","country":"XW","media":[]}`)
			})
			rg, err := mb.GetReleaseGroup(ctx, "rg-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(rg.Country).To(BeEmpty())
		})

		It("reads featured artists only after a feat. join phrase", func() {
			serve(
				func(string) *http.Response { return jsonResponse(200, heavyRelease) },
			)
			rg, err := mb.GetReleaseGroup(ctx, "rg-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(
				rg.Tracks[0].Featuring,
			).To(Equal([]PersonInfo{{Name: "A Guest", MBID: "a-g"}}))
			Expect(rg.Tracks[1].Featuring).To(BeEmpty())
		})

		It("keeps the artists of a collaboration out of featuring", func() {
			serve(func(string) *http.Response {
				return jsonResponse(
					200,
					`{"id":"rel-1","media":[{"position":1,"tracks":[{"position":1,"title":"T","recording":{"id":"r"},"artist-credit":[{"name":"A","joinphrase":" & ","artist":{"id":"a","name":"A"}},{"name":"B","joinphrase":"","artist":{"id":"b","name":"B"}}]}]}]}`,
				)
			})
			rg, err := mb.GetReleaseGroup(ctx, "rg-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(rg.Tracks[0].Featuring).To(BeEmpty())
		})

		It("reads each track's credited artists", func() {
			serve(func(string) *http.Response {
				return jsonResponse(
					200,
					`{"id":"rel-1","media":[{"position":1,"tracks":[
						{"position":1,"title":"Self Esteem","recording":{"id":"r1"},"artist-credit":[{"name":"311","joinphrase":"","artist":{"id":"a-311","name":"311"}}]},
						{"position":2,"title":"Down","recording":{"id":"r2"},"artist-credit":[{"name":"The Offspring","joinphrase":"","artist":{"id":"a-off","name":"The Offspring"}}]}]}]}`,
				)
			})
			rg, err := mb.GetReleaseGroup(ctx, "rg-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(
				rg.Tracks[0].Artists,
			).To(Equal([]PersonInfo{{Name: "311", MBID: "a-311"}}))
			Expect(
				rg.Tracks[1].Artists,
			).To(Equal([]PersonInfo{{Name: "The Offspring", MBID: "a-off"}}))
		})

		It("splits a track's artists from its featured ones", func() {
			serve(func(string) *http.Response {
				return jsonResponse(
					200,
					`{"id":"rel-1","media":[{"position":1,"tracks":[{"position":1,"title":"T","recording":{"id":"r"},"artist-credit":[
						{"name":"A","joinphrase":" & ","artist":{"id":"a","name":"A"}},
						{"name":"B","joinphrase":" feat. ","artist":{"id":"b","name":"B"}},
						{"name":"C","joinphrase":"","artist":{"id":"c","name":"C"}}]}]}]}`,
				)
			})
			rg, err := mb.GetReleaseGroup(ctx, "rg-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(rg.Tracks[0].Artists).To(Equal([]PersonInfo{
				{Name: "A", MBID: "a"}, {Name: "B", MBID: "b"},
			}))
			Expect(rg.Tracks[0].ArtistCredit).To(Equal("A & B"))
			Expect(
				rg.Tracks[0].Featuring,
			).To(Equal([]PersonInfo{{Name: "C", MBID: "c"}}))
		})

		It("keeps MusicBrainz's join phrase in a track's artist credit", func() {
			serve(func(string) *http.Response {
				return jsonResponse(
					200,
					`{"id":"rel-1","media":[{"position":1,"tracks":[{"position":1,"title":"T","recording":{"id":"r"},"artist-credit":[
						{"name":"A","joinphrase":" x ","artist":{"id":"a","name":"A"}},
						{"name":"Bee","joinphrase":"","artist":{"id":"b","name":"B"}}]}]}]}`,
				)
			})
			rg, err := mb.GetReleaseGroup(ctx, "rg-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(rg.Tracks[0].ArtistCredit).To(Equal("A x B"))
		})

		It("names a track's artist canonically", func() {
			serve(func(string) *http.Response {
				return jsonResponse(
					200,
					`{"id":"rel-1","media":[{"position":1,"tracks":[{"position":1,"title":"T","recording":{"id":"r"},"artist-credit":[{"name":"Offspring","joinphrase":"","artist":{"id":"a-off","name":"The Offspring"}}]}]}]}`,
				)
			})
			rg, err := mb.GetReleaseGroup(ctx, "rg-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(rg.Tracks[0].Artists[0].Name).To(Equal("The Offspring"))
		})

		It("marks bonus tracks only when MusicBrainz says so", func() {
			serve(
				func(string) *http.Response { return jsonResponse(200, heavyRelease) },
			)
			rg, err := mb.GetReleaseGroup(ctx, "rg-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(
				[]bool{rg.Tracks[0].Bonus, rg.Tracks[1].Bonus, rg.Tracks[2].Bonus},
			).
				To(Equal([]bool{false, true, true}))
		})

		It(
			"reads writers with their part in the work, deduped per person and part",
			func() {
				serve(
					func(string) *http.Response { return jsonResponse(200, heavyRelease) },
				)
				rg, err := mb.GetReleaseGroup(ctx, "rg-1")
				Expect(err).NotTo(HaveOccurred())
				Expect(rg.Tracks[0].Writers).To(Equal([]CreditInfo{
					{
						Name: "Kurt Cobain", MBID: "a-kurt",
						Role: "writer",
					},
					{
						Name: "Kurt Cobain", MBID: "a-kurt",
						Role: "lyricist",
					},
					{
						Name: "Krist Novoselic",
						MBID: "a-krist",
						Role: "composer",
					},
					{
						Name: "An Orchestrator",
						MBID: "a-orc",
						Role: "arranger",
					},
				}))
			},
		)

		It("keeps each recording's own credits and performers on its track", func() {
			serve(
				func(string) *http.Response { return jsonResponse(200, heavyRelease) },
			)
			rg, err := mb.GetReleaseGroup(ctx, "rg-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(rg.Tracks[0].Credits).To(Equal([]CreditInfo{
				{
					Name: "A Conductor", MBID: "a-cond",
					Role: "conductor",
				},
				{
					Name: "Andy Wallace", MBID: "a-andy",
					Role: "mix",
				},
			}))
			Expect(rg.Tracks[0].Performers).To(Equal([]PerformerInfo{{
				Name: "Kurt Cobain", MBID: "a-kurt",
				Instruments: []string{"guitar", "lead vocals"},
			}}))
			Expect(rg.Tracks[1].Credits).To(BeEmpty())
			Expect(rg.Tracks[1].Performers).To(BeEmpty())
		})

		It("reads production credits, deduped on person and role", func() {
			serve(
				func(string) *http.Response { return jsonResponse(200, heavyRelease) },
			)
			rg, err := mb.GetReleaseGroup(ctx, "rg-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(rg.Credits).To(ConsistOf(
				CreditInfo{
					Name: "Butch Vig", MBID: "a-butch",
					Role: "producer",
				},
				CreditInfo{
					Name: "Robert Fisher", MBID: "a-rob",
					Role: "artwork",
				},
				CreditInfo{
					Name: "Andy Wallace", MBID: "a-andy",
					Role: "mix",
				},
				CreditInfo{
					Name: "A Conductor", MBID: "a-cond",
					Role: "conductor",
				},
			))
		})

		It("folds performers over the recordings and counts them", func() {
			serve(
				func(string) *http.Response { return jsonResponse(200, heavyRelease) },
			)
			rg, err := mb.GetReleaseGroup(ctx, "rg-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(rg.Performers).To(Equal([]PerformerInfo{{
				Name: "Kurt Cobain", MBID: "a-kurt",
				Instruments: []string{"guitar", "lead vocals"},
				Recordings:  1,
			}}))
			Expect(rg.PerformerRecordings).To(Equal(1))
		})

		It("takes the studio from recorded-at place relationships", func() {
			serve(
				func(string) *http.Response { return jsonResponse(200, heavyRelease) },
			)
			rg, err := mb.GetReleaseGroup(ctx, "rg-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(rg.Studio).To(Equal("Sound City"))
		})

		It("retries once with the light call when the heavy one fails", func() {
			incs := serve(func(inc string) *http.Response {
				if inc == "recordings+artist-credits+labels" {
					return jsonResponse(
						200,
						`{"id":"rel-1","label-info":[{"label":{"name":"DGC"}}],"media":[{"position":1,"tracks":[{"position":1,"title":"T","length":1000,"recording":{"id":"r"}}]}]}`,
					)
				}
				return jsonResponse(500, `{}`)
			})
			rg, err := mb.GetReleaseGroup(ctx, "rg-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(*incs).To(HaveLen(2))
			Expect((*incs)[1]).To(Equal("recordings+artist-credits+labels"))
			Expect(rg.CreditsComplete).To(BeFalse())
			Expect(rg.Label).To(Equal("DGC"))
			Expect(rg.Tracks).To(HaveLen(1))
			Expect(rg.Credits).To(BeEmpty())
			Expect(rg.Performers).To(BeEmpty())
		})

		It("does not retry a rate limit", func() {
			incs := serve(func(string) *http.Response {
				resp := jsonResponse(503, `{}`)
				resp.Header.Set("Retry-After", "7")
				return resp
			})
			_, err := mb.GetReleaseGroup(ctx, "rg-1")
			Expect(err).To(MatchError(ErrRateLimited))
			Expect(*incs).To(HaveLen(1))
		})

		It("does not retry an unavailable MusicBrainz", func() {
			incs := serve(
				func(string) *http.Response { return jsonResponse(503, `{}`) },
			)
			_, err := mb.GetReleaseGroup(ctx, "rg-1")
			Expect(err).To(MatchError(ErrUnavailable))
			Expect(*incs).To(HaveLen(1))
		})

		It("does not retry a missing release", func() {
			incs := serve(
				func(string) *http.Response { return jsonResponse(404, `{}`) },
			)
			_, err := mb.GetReleaseGroup(ctx, "rg-1")
			Expect(err).To(MatchError(ErrNotFound))
			Expect(*incs).To(HaveLen(1))
		})

		It(
			"falls back to the canonical release's media when no release lists any",
			func() {
				mb.client.Transport = mbRoundTripper(
					func(r *http.Request) (*http.Response, error) {
						switch r.URL.Path {
						case "/ws/2/release-group/rg-1":
							return jsonResponse(
								200,
								`{"id":"rg-1","title":"X","releases":[{"id":"rel-1","status":"Official","date":"1991"}]}`,
							), nil
						case "/ws/2/release/rel-1":
							return jsonResponse(
								200,
								`{"id":"rel-1","media":[{"position":1,"format":"CD","tracks":[]}]}`,
							), nil
						}
						return jsonResponse(404, `{}`), nil
					},
				)
				rg, err := mb.GetReleaseGroup(ctx, "rg-1")
				Expect(err).NotTo(HaveOccurred())
				Expect(rg.Media).To(Equal([]string{"cd"}))
			},
		)

		It(
			"answers a release group with no releases without a release call",
			func() {
				mb.client.Transport = mbRoundTripper(
					func(r *http.Request) (*http.Response, error) {
						if r.URL.Path == "/ws/2/release-group/rg-1" {
							return jsonResponse(
								200,
								`{"id":"rg-1","title":"X","releases":[]}`,
							), nil
						}
						Fail("unexpected request " + r.URL.Path)
						return nil, nil
					},
				)
				rg, err := mb.GetReleaseGroup(ctx, "rg-1")
				Expect(err).NotTo(HaveOccurred())
				Expect(rg.Tracks).To(BeEmpty())
				Expect(rg.ReleaseMBID).To(BeEmpty())
			},
		)

		It("ranks an undated official release after a dated one", func() {
			mb.client.Transport = mbRoundTripper(
				func(r *http.Request) (*http.Response, error) {
					switch r.URL.Path {
					case "/ws/2/release-group/rg-1":
						return jsonResponse(
							200,
							`{"id":"rg-1","title":"X","primary-type":"Album","releases":[{"id":"undated","status":"Official","date":""},{"id":"dated","status":"Official","date":"1999-05-01"}]}`,
						), nil
					case "/ws/2/release/dated":
						return jsonResponse(200, `{"id":"dated","media":[]}`), nil
					}
					return jsonResponse(404, `{}`), nil
				},
			)
			rg, err := mb.GetReleaseGroup(ctx, "rg-1")
			Expect(err).NotTo(HaveOccurred())
			Expect(rg.ReleaseMBID).To(Equal("dated"))
		})

		It("ranks a partial date after the fuller dates inside its period", func() {
			// Omens: a Russian pressing dated "2022", three bonus tracks,
			// beside the standard edition released 2022-10-07.
			Expect(canonicalRelease([]mbRelease{
				{ID: "year", Status: "Official", Date: "2022"},
				{ID: "month", Status: "Official", Date: "2022-10"},
				{ID: "day", Status: "Official", Date: "2022-10-07"},
			}, config.MusicEditionsConfig{})).To(Equal("day"))
			Expect(canonicalRelease([]mbRelease{
				{ID: "year", Status: "Official", Date: "2022"},
				{ID: "month", Status: "Official", Date: "2022-10"},
			}, config.MusicEditionsConfig{})).To(Equal("month"))
		})

		It("takes the standard edition among releases out the same day", func() {
			cd := func(n int) mbMedium { return mbMedium{Format: "CD", TrackCount: n} }
			dvd := mbMedium{Format: "DVD", TrackCount: 8}
			// Feathers & Flesh: CD + live DVD and the deluxe listed first.
			Expect(canonicalRelease([]mbRelease{
				{
					ID:     "cd-dvd",
					Status: "Official",
					Date:   "2016-05-13",
					Media:  []mbMedium{cd(14), dvd},
				},
				{
					ID:     "deluxe",
					Status: "Official",
					Date:   "2016-05-13",
					Media:  []mbMedium{cd(16), dvd},
				},
				{
					ID:     "vinyl",
					Status: "Official",
					Date:   "2016-05-13",
					Media:  []mbMedium{cd(10), cd(4)},
				},
				{
					ID:     "us-cd",
					Status: "Official",
					Date:   "2016-05-13",
					Media:  []mbMedium{cd(16)},
				},
			}, config.MusicEditionsConfig{})).To(Equal("cd-dvd"))
			Expect(canonicalRelease([]mbRelease{
				{
					ID:     "deluxe",
					Status: "Official",
					Date:   "2016-05-13",
					Media:  []mbMedium{cd(16)},
				},
				{ID: "uncounted", Status: "Official", Date: "2016-05-13"},
				{
					ID:     "standard",
					Status: "Official",
					Date:   "2016-05-13",
					Media:  []mbMedium{cd(14)},
				},
			}, config.MusicEditionsConfig{})).To(Equal("standard"))
			Expect(canonicalRelease([]mbRelease{
				{
					ID:     "later",
					Status: "Official",
					Date:   "2016-06-01",
					Media:  []mbMedium{cd(10)},
				},
				{
					ID:     "deluxe",
					Status: "Official",
					Date:   "2016-05-13",
					Media:  []mbMedium{cd(16)},
				},
			}, config.MusicEditionsConfig{})).To(Equal("deluxe"))
		})

		Describe("with an edition preference", func() {
			digital := mbMedium{Format: "Digital Media", TrackCount: 11}
			cdM := mbMedium{Format: "CD", TrackCount: 11}
			vinyl := mbMedium{Format: `12" Vinyl`, TrackCount: 11}
			// Hammered: the German CD came out first, the worldwide digital
			// release four years later.
			releases := []mbRelease{
				{
					ID:      "de-cd",
					Status:  "Official",
					Date:    "2002-04-08",
					Country: "DE",
					Media:   []mbMedium{cdM},
				},
				{
					ID:      "de-vinyl",
					Status:  "Official",
					Date:    "2002-04-08",
					Country: "DE",
					Media:   []mbMedium{vinyl},
				},
				{
					ID:      "jp-digital",
					Status:  "Official",
					Date:    "2005-01-01",
					Country: "JP",
					Media:   []mbMedium{digital},
				},
				{
					ID:      "xw-digital",
					Status:  "Official",
					Date:    "2006-08-25",
					Country: "XW",
					Media:   []mbMedium{digital},
				},
				{
					ID:      "xw-bootleg",
					Status:  "Bootleg",
					Date:    "2001-01-01",
					Country: "XW",
					Media:   []mbMedium{digital},
				},
			}

			It("keeps the earliest release without one", func() {
				Expect(canonicalRelease(releases, config.MusicEditionsConfig{})).
					To(Equal("de-cd"))
			})

			It("takes the earliest release of the preferred format", func() {
				Expect(canonicalRelease(releases, config.MusicEditionsConfig{
					Formats: []string{"digital"},
				})).To(Equal("jp-digital"))
				Expect(canonicalRelease(releases, config.MusicEditionsConfig{
					Formats: []string{"vinyl", "cd"},
				})).To(Equal("de-vinyl"))
			})

			It("takes the preferred country within the preferred format", func() {
				Expect(canonicalRelease(releases, config.MusicEditionsConfig{
					Formats:   []string{"digital"},
					Countries: []string{"XW", "XE"},
				})).To(Equal("xw-digital"))
			})

			It("picks the same release among the official editions", func() {
				editions := make([]ReleaseEdition, 0, len(releases))
				for _, r := range releases {
					if e := toEdition(r); e.Official {
						editions = append(editions, e)
					}
				}
				for _, prefs := range []config.MusicEditionsConfig{
					{},
					{Formats: []string{"vinyl", "cd"}},
					{Formats: []string{"digital"}, Countries: []string{"XW", "XE"}},
				} {
					Expect(PreferredEdition(editions, prefs).MBID).
						To(Equal(canonicalRelease(releases, prefs)))
				}
			})

			It("ranks a country alone when no format is preferred", func() {
				Expect(canonicalRelease(releases, config.MusicEditionsConfig{
					Countries: []string{"XW"},
				})).To(Equal("xw-digital"))
			})

			It("falls back to the dates when nothing preferred is released", func() {
				Expect(canonicalRelease(releases, config.MusicEditionsConfig{
					Formats:   []string{"cassette"},
					Countries: []string{"US"},
				})).To(Equal("de-cd"))
			})

			Describe("and a lyrics preference", func() {
				// Chocolate Starfish: the worldwide digital release is the
				// clean one, the explicit one carries no country.
				starfish := []mbRelease{
					{
						ID:      "us-cd",
						Status:  "Official",
						Date:    "2000-10-17",
						Country: "US",
						Media:   []mbMedium{cdM},
					},
					{
						ID:       "explicit",
						Status:   "Official",
						Date:     "2015-07-24",
						Disambig: "explicit",
						Media:    []mbMedium{digital},
					},
					{
						ID:       "xw-clean",
						Status:   "Official",
						Date:     "2015-07-24",
						Country:  "XW",
						Disambig: "clean",
						Media:    []mbMedium{digital},
					},
				}
				xwDigital := func(lyrics string) config.MusicEditionsConfig {
					return config.MusicEditionsConfig{
						Formats:   []string{"digital"},
						Countries: []string{"XW"},
						Lyrics:    lyrics,
					}
				}

				It(
					"takes the uncensored release over the preferred country",
					func() {
						Expect(canonicalRelease(starfish, xwDigital("uncensored"))).
							To(Equal("explicit"))
						// Empty is the default.
						Expect(canonicalRelease(starfish, xwDigital(""))).
							To(Equal("explicit"))
					},
				)

				It("takes the censored release first when asked to", func() {
					Expect(canonicalRelease(starfish, xwDigital("censored"))).
						To(Equal("xw-clean"))
				})

				It("ranks both alike with any", func() {
					Expect(canonicalRelease(starfish, xwDigital("any"))).
						To(Equal("xw-clean"))
				})

				It("ranks a censored release before a voiceless one", func() {
					Expect(canonicalRelease([]mbRelease{
						{
							ID:       "instrumental",
							Status:   "Official",
							Date:     "2011-02-05",
							Disambig: "instrumentals",
							Media:    []mbMedium{cdM},
						},
						{
							ID:       "edited",
							Status:   "Official",
							Date:     "2011-12-02",
							Disambig: "edited tracks",
							Media:    []mbMedium{cdM},
						},
						{
							ID:     "sung",
							Status: "Official",
							Date:   "2011-12-02",
							Media:  []mbMedium{cdM},
						},
					}, config.MusicEditionsConfig{Lyrics: "censored"})).
						To(Equal("edited"))
				})
			})

			It(
				"ranks a release without its vocals last whatever lyrics says",
				func() {
					for _, lyrics := range []string{"", "uncensored", "censored", "any"} {
						Expect(canonicalRelease([]mbRelease{
							{
								ID:       "karaoke",
								Status:   "Official",
								Date:     "2001-01-01",
								Disambig: "Karaoke",
								Media:    []mbMedium{digital},
							},
							{
								ID:       "xw-instrumentals",
								Status:   "Official",
								Date:     "2001-01-01",
								Country:  "XW",
								Disambig: "instrumental",
								Media:    []mbMedium{digital},
							},
							{
								ID:     "de-cd",
								Status: "Official",
								Date:   "2014-06-24",
								Media:  []mbMedium{cdM},
							},
						}, config.MusicEditionsConfig{
							Formats:   []string{"digital"},
							Countries: []string{"XW"},
							Lyrics:    lyrics,
						})).To(Equal("de-cd"), "lyrics %q", lyrics)
					}
				},
			)

			It("reads only whole words as censored", func() {
				Expect(releaseVariant("uncensored", "uncensored")).To(Equal(0))
				Expect(releaseVariant("unedited version", "uncensored")).To(Equal(0))
				Expect(releaseVariant("explicit lyrics", "uncensored")).To(Equal(0))
				Expect(releaseVariant("clean, edited", "uncensored")).To(Equal(1))
				Expect(releaseVariant("cleaned", "uncensored")).To(Equal(1))
				Expect(releaseVariant("Edited Tracks", "uncensored")).To(Equal(1))
				Expect(releaseVariant("2023 Abbey Road remaster", "uncensored")).
					To(Equal(0))
				Expect(releaseVariant("a cappella", "any")).To(Equal(2))
			})

			It("counts a release mixing families as none of them", func() {
				Expect(canonicalRelease([]mbRelease{
					{
						ID:     "box",
						Status: "Official",
						Date:   "2000",
						Media:  []mbMedium{cdM, vinyl},
					},
					{
						ID:     "vinyl",
						Status: "Official",
						Date:   "2010",
						Media:  []mbMedium{vinyl},
					},
				}, config.MusicEditionsConfig{Formats: []string{"cd", "vinyl"}})).
					To(Equal("vinyl"))
			})

			It("leaves a video disc out of the family", func() {
				dvd := mbMedium{Format: "DVD", TrackCount: 8}
				Expect(canonicalRelease([]mbRelease{
					{
						ID:     "vinyl",
						Status: "Official",
						Date:   "2000",
						Media:  []mbMedium{vinyl},
					},
					{
						ID:     "cd-dvd",
						Status: "Official",
						Date:   "2001",
						Media:  []mbMedium{cdM, dvd},
					},
				}, config.MusicEditionsConfig{Formats: []string{"cd"}})).
					To(Equal("cd-dvd"))
			})
		})

		It("still takes a partial date from an earlier period", func() {
			Expect(canonicalRelease([]mbRelease{
				{ID: "later", Status: "Official", Date: "2023-01-01"},
				{ID: "year", Status: "Official", Date: "2022"},
				{ID: "undated", Status: "Official"},
			}, config.MusicEditionsConfig{})).To(Equal("year"))
		})
	})

	Describe("SearchReleaseGroups", func() {
		It("queries by artist and title", func() {
			var gotQuery, gotPath string
			mb.client.Transport = mbRoundTripper(
				func(r *http.Request) (*http.Response, error) {
					gotQuery = r.URL.Query().Get("query")
					gotPath = r.URL.Path
					return jsonResponse(
						200,
						`{"release-groups":[{"id":"rg-1","title":"Nevermind","primary-type":"Album","first-release-date":"1991-09-24","artist-credit":[{"artist":{"id":"mbid-1","name":"Nirvana"}}],"score":100}]}`,
					), nil
				},
			)
			res, err := mb.SearchReleaseGroups(ctx, "Nirvana", "Nevermind")
			Expect(err).NotTo(HaveOccurred())
			Expect(res).To(HaveLen(1))
			Expect(res[0].MBID).To(Equal("rg-1"))
			Expect(res[0].ArtistMBID).To(Equal("mbid-1"))
			Expect(res[0].ArtistName).To(Equal("Nirvana"))
			Expect(res[0].Score).To(BeEquivalentTo(100))
			Expect(gotPath).To(Equal("/ws/2/release-group"))
			Expect(gotQuery).To(ContainSubstring(`releasegroup:"Nevermind"`))
			Expect(gotQuery).To(ContainSubstring(`artist:"Nirvana"`))
		})

		It("searches by title alone when the artist is empty", func() {
			var gotQuery string
			mb.client.Transport = mbRoundTripper(
				func(r *http.Request) (*http.Response, error) {
					gotQuery = r.URL.Query().Get("query")
					return jsonResponse(200, `{"release-groups":[]}`), nil
				},
			)
			_, err := mb.SearchReleaseGroups(ctx, "", "Nevermind")
			Expect(err).NotTo(HaveOccurred())
			Expect(gotQuery).To(Equal(`releasegroup:"Nevermind"`))
		})

		It("escapes embedded quotes", func() {
			var gotQuery string
			mb.client.Transport = mbRoundTripper(
				func(r *http.Request) (*http.Response, error) {
					gotQuery = r.URL.Query().Get("query")
					return jsonResponse(200, `{"release-groups":[]}`), nil
				},
			)
			_, err := mb.SearchReleaseGroups(ctx, "", `The "Best" Of`)
			Expect(err).NotTo(HaveOccurred())
			Expect(gotQuery).To(ContainSubstring(`releasegroup:"The \"Best\" Of"`))
		})
	})

	Describe("SearchRecordings", func() {
		// The shape of MusicBrainz's recording search: a release carries its own
		// artist-credit only where it differs from the recording's (a
		// compilation), and its release-group may leave its title out.
		const payload = `{"recordings":[{"id":"rec-1","score":100,"title":"Time Moves Slow","length":290123,
			"artist-credit":[{"name":"BADBADNOTGOOD","artist":{"id":"a-1","name":"BADBADNOTGOOD","sort-name":"BADBADNOTGOOD"}}],
			"first-release-date":"2016-07-08",
			"releases":[
				{"id":"rel-1","title":"IV","status":"Official","date":"2016-07-08",
				 "release-group":{"id":"rg-1","title":"IV","primary-type":"Album"}},
				{"id":"rel-2","title":"Late Night Tales","date":"2018",
				 "artist-credit":[{"name":"Various Artists","artist":{"id":"89ad4ac3-39f7-470e-963a-56509c546377","name":"Various Artists"}}],
				 "release-group":{"id":"rg-2","primary-type":"Album","secondary-types":["Compilation"]}}
			]},
			{"id":"rec-2","title":"Untimed"}]}`

		It("searches title and artist credit and reads each release", func() {
			var gotQuery, gotLimit, gotPath string
			mb.client.Transport = mbRoundTripper(
				func(r *http.Request) (*http.Response, error) {
					gotPath = r.URL.Path
					gotQuery = r.URL.Query().Get("query")
					gotLimit = r.URL.Query().Get("limit")
					return jsonResponse(200, payload), nil
				},
			)

			res, err := mb.SearchRecordings(ctx, ` time: "moves" `)

			Expect(err).NotTo(HaveOccurred())
			Expect(gotPath).To(HaveSuffix("/recording"))
			Expect(gotLimit).To(Equal("25"))
			Expect(gotQuery).To(Equal(
				`recording:(time\: \"moves\") OR artist:(time\: \"moves\")`,
			))
			Expect(res).To(Equal([]RecordingSearchResult{{
				MBID: "rec-1", Title: "Time Moves Slow", Duration: 290,
				ArtistMBID: "a-1", ArtistName: "BADBADNOTGOOD",
				Releases: []RecordingRelease{{
					GroupMBID: "rg-1", Title: "IV", Type: AlbumTypeAlbum,
					Date: "2016-07-08", Official: true, ArtistMBID: "a-1",
				}, {
					GroupMBID: "rg-2", Title: "Late Night Tales",
					Type: AlbumTypeCompilation, Date: "2018",
					ArtistMBID: "89ad4ac3-39f7-470e-963a-56509c546377",
				}},
			}, {MBID: "rec-2", Title: "Untimed"}}))
		})
	})

	Describe("RecordingReleases", func() {
		It("browses every page of the releases holding the recording", func() {
			var offsets []string
			mb.client.Transport = mbRoundTripper(
				func(r *http.Request) (*http.Response, error) {
					Expect(r.URL.Path).To(HaveSuffix("/release"))
					Expect(r.URL.Query().Get("recording")).To(Equal("rec-1"))
					Expect(r.URL.Query().Get("limit")).To(Equal("100"))
					offsets = append(offsets, r.URL.Query().Get("offset"))
					if r.URL.Query().Get("offset") == "0" {
						return jsonResponse(
							200,
							`{"release-count":3,"releases":[{"id":"rel-1"},{"id":"rel-2"}]}`,
						), nil
					}
					return jsonResponse(200,
						`{"release-count":3,"releases":[{"id":"rel-3"}]}`), nil
				},
			)

			ids, err := mb.RecordingReleases(ctx, "rec-1")

			Expect(err).NotTo(HaveOccurred())
			Expect(ids).To(Equal([]string{"rel-1", "rel-2", "rel-3"}))
			Expect(offsets).To(Equal([]string{"0", "2"}))
		})
	})

	Describe("SearchReleaseGroupsFreeText", func() {
		It("searches title and artist credit with the syntax escaped", func() {
			var gotQuery, gotLimit string
			mb.client.Transport = mbRoundTripper(
				func(r *http.Request) (*http.Response, error) {
					gotQuery = r.URL.Query().Get("query")
					gotLimit = r.URL.Query().Get("limit")
					return jsonResponse(
						200,
						`{"release-groups":[{"id":"rg-1","title":"Nevermind","primary-type":"Album","first-release-date":"1991-09-24","artist-credit":[{"artist":{"id":"mbid-1","name":"Nirvana"}}],"score":100}]}`,
					), nil
				},
			)
			res, err := mb.SearchReleaseGroupsFreeText(ctx, `nirvana: "nevermind"`)
			Expect(err).NotTo(HaveOccurred())
			Expect(res).To(HaveLen(1))
			Expect(res[0].ArtistMBID).To(Equal("mbid-1"))
			Expect(gotLimit).To(Equal("20"))
			Expect(gotQuery).To(Equal(
				`releasegroup:(nirvana\: \"nevermind\") OR artist:(nirvana\: \"nevermind\")`,
			))
		})
	})

	Describe("StudioAlbumsOfGenre", func() {
		search := func(genre, body string) ([]ReleaseGroupSearchResult, url.Values) {
			GinkgoHelper()
			var got url.Values
			mb.client.Transport = mbRoundTripper(
				func(r *http.Request) (*http.Response, error) {
					Expect(r.URL.Path).To(Equal("/ws/2/release-group"))
					got = r.URL.Query()
					return jsonResponse(200, body), nil
				},
			)
			res, err := mb.StudioAlbumsOfGenre(ctx, genre, []string{"rg-1", "rg-2"})
			Expect(err).NotTo(HaveOccurred())
			return res, got
		}
		titles := func(res []ReleaseGroupSearchResult) []string {
			out := make([]string, len(res))
			for i, r := range res {
				out[i] = r.Title
			}
			return out
		}

		It("asks for the studio albums among the ids in one search", func() {
			res, got := search("Ambient", `{"release-groups":[{"id":"rg-1",
				"title":"Ambient 1","primary-type":"Album","score":100,
				"secondary-types":["Soundtrack"],"first-release-date":"1978-03",
				"artist-credit":[{"artist":{"id":"a-1","name":"Brian Eno"}}],
				"tags":[{"name":"ambient","count":2}]}]}`)

			Expect(got.Get("limit")).To(Equal("100"))
			Expect(got.Get("query")).To(Equal(
				`rgid:(rg-1 OR rg-2) AND tag:"Ambient" AND primarytype:album` +
					` AND NOT secondarytype:(Compilation OR Live OR Remix` +
					` OR "DJ-mix" OR "Mixtape/Street" OR Demo)`,
			))
			released := time.Date(1978, 3, 1, 0, 0, 0, 0, time.UTC)
			Expect(res).To(Equal([]ReleaseGroupSearchResult{{
				MBID: "rg-1", Title: "Ambient 1", Type: AlbumTypeAlbum,
				ReleaseDate: &released, OriginalDate: "1978-03",
				ArtistMBID: "a-1", ArtistName: "Brian Eno", Score: 100,
			}}))
		})

		It("keeps a genre's own syntax inside the quotes", func() {
			_, got := search(`a" OR tag:b`, `{"release-groups":[]}`)
			Expect(got.Get("query")).
				To(ContainSubstring(` AND tag:"a\" OR tag:b" AND primarytype:album`))
		})

		It("drops the albums the genre is only a secondary tag of", func() {
			res, _ := search("Ambient", `{"release-groups":[
				{"id":"1","title":"half","tags":[{"name":"rock","count":4},{"name":"ambient","count":2}]},
				{"id":"2","title":"under half","tags":[{"name":"rock","count":5},{"name":"ambient","count":2}]},
				{"id":"3","title":"voted down","tags":[{"name":"ambient","count":0}]},
				{"id":"4","title":"untagged"}]}`)
			Expect(titles(res)).To(Equal([]string{"half"}))
		})

		It("reads a hyphen in a tag as a space", func() {
			body := `{"release-groups":[
				{"id":"1","title":"hyphen","tags":[{"name":"Hip-Hop","count":3}]},
				{"id":"2","title":"space","tags":[{"name":"hip hop","count":3}]}]}`
			for _, genre := range []string{"Hip Hop", "hip-hop"} {
				res, _ := search(genre, body)
				Expect(titles(res)).To(Equal([]string{"hyphen", "space"}), genre)
			}
		})

		It("sends nothing for no ids", func() {
			mb.client.Transport = mbRoundTripper(
				func(*http.Request) (*http.Response, error) {
					Fail("no request expected")
					return nil, nil
				},
			)
			Expect(mb.StudioAlbumsOfGenre(ctx, "Ambient", nil)).To(BeEmpty())
		})

		It("passes a failure through", func() {
			mb.client.Transport = mbRoundTripper(
				func(*http.Request) (*http.Response, error) {
					return jsonResponse(500, `{}`), nil
				},
			)
			_, err := mb.StudioAlbumsOfGenre(ctx, "Ambient", []string{"rg-1"})
			Expect(err).To(HaveOccurred())
		})
	})
})
