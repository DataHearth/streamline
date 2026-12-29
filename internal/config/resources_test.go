package config_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	defs "github.com/datahearth/streamline/internal/cardigann"
	"github.com/datahearth/streamline/internal/cardigann/definitions"
	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/testutil/cardiganntest"
	"github.com/datahearth/streamline/internal/testutil/configtest"
)

var _ = Describe("Resource entries", Label("unit", "config"), func() {
	It("loads media servers, download clients, indexers, quality profiles", func() {
		c := configtest.Setup(map[string]any{
			"media_server": map[string]any{
				"servers": []map[string]any{
					{
						"name":        "home-plex",
						"server_type": "plex",
						"host":        "http://plex:32400",
						"api_key":     "tok",
					},
				},
			},
			"download_clients": []map[string]any{
				{
					"name":        "qbit",
					"client_type": "qbittorrent",
					"host":        "qbit",
					"port":        8080,
					"auth_method": "password",
				},
			},
			"indexers": []map[string]any{
				{
					"name":     "torznab1",
					"host":     "idx",
					"port":     9117,
					"api_key":  "k",
					"protocol": "torznab",
				},
			},
			"quality_profiles": []map[string]any{
				{
					"name":                 "hd",
					"preferred_resolution": "1080p",
					"min_resolution":       "720p",
				},
			},
			"movie_quality_default_profile":  "hd",
			"series_quality_default_profile": "hd",
		})
		Expect(c.MediaServer.Servers).To(HaveLen(1))
		Expect(c.MediaServer.Servers[0].Name).To(Equal("home-plex"))
		Expect(c.DownloadClients).To(HaveLen(1))
		Expect(c.Indexers).To(HaveLen(1))
		Expect(c.QualityProfiles).To(HaveLen(1))
		Expect(c.MovieQualityDefaultProfile).To(Equal("hd"))
	})
})

var _ = Describe("Library quality globals", Label("unit", "config"), func() {
	It("defaults the global quality knobs", func() {
		c := configtest.Setup()
		Expect(c.Library.NoMatchCooldown).To(Equal("6h"))
		Expect(c.Library.MaxGrabFailures).To(Equal(uint8(3)))
	})
})

var _ = Describe("FFmpeg config", Label("unit", "config"), func() {
	It("defaults ffmpeg to enabled with PATH lookup", func() {
		c := configtest.Setup()
		Expect(c.FFmpeg.Enabled).To(BeTrue())
		Expect(c.FFmpeg.Path).To(BeEmpty())
	})
})

var _ = Describe(
	"quality default profile validation",
	Label("unit", "config"),
	func() {
		It("rejects a movie default that names no existing profile", func() {
			c := configtest.Setup()
			c.MovieQualityDefaultProfile = "missing"
			err := c.Validate()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("movie_quality_default_profile"))
			Expect(
				err.Error(),
			).NotTo(ContainSubstring("series_quality_default_profile"))
		})

		It("rejects a series default that names no existing profile", func() {
			c := configtest.Setup()
			c.SeriesQualityDefaultProfile = "missing"
			err := c.Validate()
			Expect(err).To(HaveOccurred())
			Expect(
				err.Error(),
			).To(ContainSubstring("series_quality_default_profile"))
			Expect(
				err.Error(),
			).NotTo(ContainSubstring("movie_quality_default_profile"))
		})

		It("accepts a default that exists", func() {
			c := configtest.Setup()
			Expect(c.Validate()).To(Succeed())
		})
	},
)

var _ = Describe(
	"quality profile resolution band validation",
	Label("unit", "config"),
	func() {
		It("rejects a min_resolution above preferred_resolution", func() {
			c := configtest.Setup()
			Expect(c.QualityProfiles).NotTo(BeEmpty())
			c.QualityProfiles[0].MinResolution = "1080p"
			c.QualityProfiles[0].PreferredResolution = "720p"

			err := c.Validate()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("min_resolution"))
			Expect(err.Error()).To(ContainSubstring("preferred_resolution"))
		})

		It("accepts an equal min and preferred", func() {
			c := configtest.Setup()
			c.QualityProfiles[0].MinResolution = "1080p"
			c.QualityProfiles[0].PreferredResolution = "1080p"
			Expect(c.Validate()).To(Succeed())
		})

		It("accepts a min below preferred", func() {
			c := configtest.Setup()
			c.QualityProfiles[0].MinResolution = "720p"
			c.QualityProfiles[0].PreferredResolution = "2160p"
			Expect(c.Validate()).To(Succeed())
		})
	},
)

var _ = Describe("ResolveQualityProfile", Label("unit", "config"), func() {
	BeforeEach(func() {
		configtest.Setup(map[string]any{
			"quality_profiles": []map[string]any{
				{
					"name":                 "default",
					"preferred_resolution": "1080p",
					"min_resolution":       "720p",
					"upgrade_allowed":      true,
				},
				{
					"name":                 "uhd",
					"preferred_resolution": "2160p",
					"min_resolution":       "1080p",
				},
			},
			"movie_quality_default_profile":  "default",
			"series_quality_default_profile": "default",
		})
	})

	It("returns the named profile", func() {
		p, ok := config.ResolveQualityProfile(config.MediaMovie, "uhd")
		Expect(ok).To(BeTrue())
		Expect(p.PreferredResolution).To(Equal("2160p"))
	})

	It("falls back to default when empty", func() {
		p, ok := config.ResolveQualityProfile(config.MediaMovie, "")
		Expect(ok).To(BeTrue())
		Expect(p.Name).To(Equal("default"))
	})

	It("falls back to default when unknown", func() {
		p, ok := config.ResolveQualityProfile(config.MediaMovie, "nope")
		Expect(ok).To(BeTrue())
		Expect(p.Name).To(Equal("default"))
	})
})

var _ = Describe("Resource pick helpers", Label("unit", "config"), func() {
	BeforeEach(func() {
		configtest.Setup(map[string]any{
			"download_clients": []map[string]any{
				{
					"name":        "low",
					"client_type": "qbittorrent",
					"host":        "a",
					"port":        1,
					"auth_method": "password",
					"priority":    1,
					"enabled":     true,
				},
				{
					"name":        "high",
					"client_type": "qbittorrent",
					"host":        "b",
					"port":        2,
					"auth_method": "password",
					"priority":    9,
					"enabled":     true,
				},
				{
					"name":        "off",
					"client_type": "qbittorrent",
					"host":        "c",
					"port":        3,
					"auth_method": "password",
					"priority":    99,
					"enabled":     false,
				},
			},
			"indexers": []map[string]any{
				{
					"name":     "on",
					"host":     "i",
					"port":     1,
					"api_key":  "k",
					"protocol": "torznab",
					"enabled":  true,
				},
				{
					"name":     "off",
					"host":     "j",
					"port":     2,
					"api_key":  "k",
					"protocol": "torznab",
					"enabled":  false,
				},
			},
		})
	})

	It("picks the highest-priority enabled download client", func() {
		dc, ok := config.PickDownloadClient()
		Expect(ok).To(BeTrue())
		Expect(dc.Name).To(Equal("high"))
	})

	It("lists only enabled indexers", func() {
		Expect(config.EnabledIndexers()).To(HaveLen(1))
		Expect(config.EnabledIndexers()[0].Name).To(Equal("on"))
	})

	It("finds a download client by name", func() {
		dc, ok := config.FindDownloadClient("low")
		Expect(ok).To(BeTrue())
		Expect(dc.Host).To(Equal("a"))
		_, ok = config.FindDownloadClient("ghost")
		Expect(ok).To(BeFalse())
	})
})

var _ = Describe("builtin download client", Label("unit", "config"), func() {
	var ctx context.Context

	BeforeEach(func() {
		ctx = context.Background()
		configtest.SetupFile()
	})

	It("accepts a builtin entry without host/port/auth", func() {
		err := config.AddDownloadClient(ctx, config.DownloadClientEntry{
			Name: "embedded", ClientType: "builtin",
			DownloadDir: "/downloads", Enabled: true,
		})
		Expect(err).NotTo(HaveOccurred())
	})

	It("rejects a negative engine limit", func() {
		for _, e := range []config.DownloadClientEntry{
			{MaxPeersPerTorrent: -1},
			{MaxUnverifiedMB: -1},
			{MaxTorrents: -1},
			{MaxActiveDownloads: -1},
		} {
			e.Name, e.ClientType, e.DownloadDir = "embedded", "builtin", "/downloads"
			Expect(config.AddDownloadClient(ctx, e)).To(HaveOccurred(), "%+v", e)
		}
	})

	It("accepts an engine limit of any size", func() {
		Expect(config.AddDownloadClient(ctx, config.DownloadClientEntry{
			Name: "embedded", ClientType: "builtin", DownloadDir: "/downloads",
			MaxPeersPerTorrent: 5000, MaxUnverifiedMB: 65536, MaxTorrents: 1000000,
		})).To(Succeed())
	})

	It("rejects a builtin entry without download_dir", func() {
		err := config.AddDownloadClient(ctx, config.DownloadClientEntry{
			Name: "embedded", ClientType: "builtin", Enabled: true,
		})
		Expect(err).To(HaveOccurred())
	})

	It("still rejects an external entry without host", func() {
		err := config.AddDownloadClient(ctx, config.DownloadClientEntry{
			Name: "qbt", ClientType: "qbittorrent", Port: 8080,
			AuthMethod: "password", Enabled: true,
		})
		Expect(err).To(HaveOccurred())
	})

	It("rejects a second builtin entry", func() {
		Expect(config.AddDownloadClient(ctx, config.DownloadClientEntry{
			Name: "one", ClientType: "builtin", DownloadDir: "/d1",
		})).To(Succeed())
		err := config.AddDownloadClient(ctx, config.DownloadClientEntry{
			Name: "two", ClientType: "builtin", DownloadDir: "/d2",
		})
		Expect(err).To(MatchError(ContainSubstring("builtin")))
	})

	It("finds the enabled builtin entry", func() {
		Expect(config.AddDownloadClient(ctx, config.DownloadClientEntry{
			Name: "embedded", ClientType: "builtin",
			DownloadDir: "/downloads", Enabled: true,
		})).To(Succeed())
		e, ok := config.BuiltinDownloadClient()
		Expect(ok).To(BeTrue())
		Expect(e.Name).To(Equal("embedded"))
	})

	It("reports no builtin entry when the only one is disabled", func() {
		Expect(config.AddDownloadClient(ctx, config.DownloadClientEntry{
			Name: "embedded", ClientType: "builtin", DownloadDir: "/downloads",
		})).To(Succeed())
		_, ok := config.BuiltinDownloadClient()
		Expect(ok).To(BeFalse())
	})
})

var _ = Describe("torrent_listen_port", Label("unit", "config"), func() {
	builtin := map[string]any{
		"name": "embedded", "client_type": "builtin",
		"download_dir": "/downloads", "enabled": true, "listen_port": 12345,
	}

	It("leaves the entry's own listen_port alone when unset", func() {
		configtest.Setup(map[string]any{
			"download_clients": []map[string]any{builtin},
		})
		e, ok := config.BuiltinDownloadClient()
		Expect(ok).To(BeTrue())
		Expect(e.ListenPort).To(Equal(uint16(12345)))
	})

	It("overrides the entry's listen_port when set", func() {
		configtest.Setup(map[string]any{
			"torrent_listen_port": 61847,
			"download_clients":    []map[string]any{builtin},
		})
		e, ok := config.BuiltinDownloadClient()
		Expect(ok).To(BeTrue())
		Expect(e.ListenPort).To(Equal(uint16(61847)))
	})

	It("supplies a port when the entry names none", func() {
		bare := map[string]any{
			"name": "embedded", "client_type": "builtin",
			"download_dir": "/downloads", "enabled": true,
		}
		configtest.Setup(map[string]any{
			"torrent_listen_port": 61847,
			"download_clients":    []map[string]any{bare},
		})
		e, ok := config.BuiltinDownloadClient()
		Expect(ok).To(BeTrue())
		Expect(e.ListenPort).To(Equal(uint16(61847)))
	})

	// The environment is the reason this key is top-level: a single underscore
	// is literal and "__" is the path separator, so STREAMLINE_TORRENT_LISTEN_PORT
	// names torrent_listen_port exactly. Nothing inside download_clients[] can
	// be reached this way, which is what forced the key out of the array.
	It("is reachable as STREAMLINE_TORRENT_LISTEN_PORT", func() {
		GinkgoT().Setenv("STREAMLINE_TORRENT_LISTEN_PORT", "61847")
		configtest.Setup(map[string]any{
			"download_clients": []map[string]any{builtin},
		})
		e, ok := config.BuiltinDownloadClient()
		Expect(ok).To(BeTrue())
		Expect(e.ListenPort).To(Equal(uint16(61847)))
	})
})

var _ = Describe("Custom formats", Label("unit", "config"), func() {
	It("loads a valid custom_formats entry and finds it by name", func() {
		configtest.Setup(map[string]any{
			"custom_formats": []map[string]any{
				{
					"name": "french-vf",
					"conditions": []map[string]any{
						{
							"type":     "release_title",
							"pattern":  `(?i)\bVFF\b`,
							"required": true,
						},
					},
				},
			},
		})
		e, ok := config.FindCustomFormat("french-vf")
		Expect(ok).To(BeTrue())
		Expect(e.Conditions).To(HaveLen(1))
		Expect(e.Conditions[0].Type).To(Equal("release_title"))

		_, ok = config.FindCustomFormat("ghost")
		Expect(ok).To(BeFalse())
	})

	It("rejects duplicate custom format names", func() {
		c := configtest.Setup()
		c.CustomFormats = []config.CustomFormatEntry{
			{
				Name: "dup",
				Conditions: []config.CustomFormatConditionEntry{
					{Type: "release_title", Pattern: "a", Required: true},
				},
			},
			{
				Name: "dup",
				Conditions: []config.CustomFormatConditionEntry{
					{Type: "release_title", Pattern: "b", Required: true},
				},
			},
		}
		Expect(c.Validate()).To(HaveOccurred())
	})

	It("rejects a user format named like a built-in", func() {
		c := configtest.Setup()
		c.CustomFormats = []config.CustomFormatEntry{
			{
				Name: "x265",
				Conditions: []config.CustomFormatConditionEntry{
					{Type: "release_title", Pattern: "a", Required: true},
				},
			},
		}
		err := c.Validate()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("x265"))
	})

	It("rejects an uncompilable regex pattern", func() {
		c := configtest.Setup()
		c.CustomFormats = []config.CustomFormatEntry{
			{
				Name: "bad-regex",
				Conditions: []config.CustomFormatConditionEntry{
					{Type: "release_title", Pattern: "(", Required: true},
				},
			},
		}
		Expect(c.Validate()).To(HaveOccurred())
	})

	It("rejects a condition with an unknown type", func() {
		c := configtest.Setup()
		c.CustomFormats = []config.CustomFormatEntry{
			{
				Name: "unknown-type",
				Conditions: []config.CustomFormatConditionEntry{
					{Type: "bogus", Required: true},
				},
			},
		}
		Expect(c.Validate()).To(HaveOccurred())
	})

	It("rejects a resolution condition with a bad value", func() {
		c := configtest.Setup()
		c.CustomFormats = []config.CustomFormatEntry{
			{
				Name: "bad-res",
				Conditions: []config.CustomFormatConditionEntry{
					{Type: "resolution", Value: "8K", Required: true},
				},
			},
		}
		Expect(c.Validate()).To(HaveOccurred())
	})

	It("rejects a format with zero conditions", func() {
		c := configtest.Setup()
		c.CustomFormats = []config.CustomFormatEntry{
			{Name: "empty", Conditions: nil},
		}
		Expect(c.Validate()).To(HaveOccurred())
	})

	It(
		"rejects a profile format reference naming neither a built-in nor a user format",
		func() {
			c := configtest.Setup()
			c.QualityProfiles = []config.QualityProfileEntry{
				{
					Name:                "default",
					PreferredResolution: "1080p",
					MinResolution:       "720p",
					Formats: []config.QualityProfileFormatScore{
						{Name: "nonexistent", Score: 10},
					},
				},
			}
			c.MovieQualityDefaultProfile = "default"
			err := c.Validate()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("nonexistent"))
		},
	)

	It(
		"still validates a config with no custom_formats or scored-profile fields",
		func() {
			c := configtest.Setup()
			Expect(c.Validate()).To(Succeed())
			Expect(c.CustomFormats).To(BeEmpty())
		},
	)
})

var _ = Describe("Transcoding config", Label("unit", "config"), func() {
	It("defaults to disabled with max_concurrent=1, max_failures=3", func() {
		c := configtest.Setup()
		Expect(c.Transcoding.Enabled).To(BeFalse())
		Expect(c.Transcoding.MaxConcurrent).To(Equal(uint8(1)))
		Expect(c.Transcoding.MaxFailures).To(Equal(uint8(3)))
		Expect(c.Transcoding.DeferSeeding).To(BeFalse())
	})

	It("round-trips defer_seeding through a patch", func() {
		configtest.SetupFile()
		on := true
		got, err := config.UpdateTranscoding(
			context.Background(),
			config.TranscodingPatch{DeferSeeding: &on},
		)
		Expect(err).NotTo(HaveOccurred())
		Expect(got.DeferSeeding).To(BeTrue())
		Expect(config.Get().Transcoding.DeferSeeding).To(BeTrue())
	})

	It(
		"round-trips a transcode policy and fills the default audio passthrough",
		func() {
			configtest.Setup(map[string]any{
				"quality_profiles": []map[string]any{
					{
						"name":                 "default",
						"preferred_resolution": "1080p",
						"min_resolution":       "1080p",
						"transcode": map[string]any{
							"if": map[string]any{
								"video_codecs": []string{"hevc"},
							},
							"to": map[string]any{
								"container":   "mkv",
								"video_codec": "hevc",
								"crf":         20,
								"preset":      "medium",
								"audio_codec": "aac",
							},
						},
					},
				},
			})

			p, ok := config.ResolveQualityProfile(config.MediaMovie, "default")
			Expect(ok).To(BeTrue())
			Expect(p.Transcode).NotTo(BeNil())
			Expect(p.Transcode.If.VideoCodecs).To(Equal([]string{"hevc"}))
			Expect(p.Transcode.To.Container).To(Equal("mkv"))
			Expect(p.Transcode.To.CRF).To(Equal(uint8(20)))
			Expect(p.Transcode.To.AudioPassthrough).
				To(Equal(config.DefaultAudioPassthrough))
		},
	)

	Describe("TranscodeEligible", func() {
		It("is false when the profile carries no transcode policy", func() {
			configtest.Setup(map[string]any{
				"transcoding": map[string]any{"enabled": true},
			})
			Expect(
				config.TranscodeEligible(config.MediaMovie, "default"),
			).To(BeFalse())
		})

		It(
			"is false when transcoding is disabled globally, even with a policy",
			func() {
				configtest.Setup(map[string]any{
					"quality_profiles": []map[string]any{
						{
							"name":                 "default",
							"preferred_resolution": "1080p",
							"min_resolution":       "1080p",
							"transcode": map[string]any{
								"to": map[string]any{
									"container":   "mkv",
									"video_codec": "hevc",
									"preset":      "medium",
									"audio_codec": "aac",
								},
							},
						},
					},
				})
				Expect(
					config.TranscodeEligible(config.MediaMovie, "default"),
				).To(BeFalse())
			},
		)

		It(
			"is true when transcoding is enabled and the profile carries a policy",
			func() {
				configtest.Setup(map[string]any{
					"transcoding": map[string]any{"enabled": true},
					"quality_profiles": []map[string]any{
						{
							"name":                 "default",
							"preferred_resolution": "1080p",
							"min_resolution":       "1080p",
							"transcode": map[string]any{
								"to": map[string]any{
									"container":   "mkv",
									"video_codec": "hevc",
									"preset":      "medium",
									"audio_codec": "aac",
								},
							},
						},
					},
				})
				Expect(
					config.TranscodeEligible(config.MediaMovie, "default"),
				).To(BeTrue())
			},
		)
	})

	It("rejects a max_video_bitrate value ParseBitrate cannot read", func() {
		c := configtest.Setup()
		c.QualityProfiles[0].Transcode = &config.TranscodePolicy{
			If: config.TranscodeIf{MaxVideoBitrate: "nope"},
			To: config.TranscodeTo{
				Container:  "mkv",
				VideoCodec: "hevc",
				Preset:     "medium",
				AudioCodec: "aac",
			},
		}
		err := c.Validate()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("max_video_bitrate"))
	})

	It("rejects a min_video_bitrate value ParseBitrate cannot read", func() {
		c := configtest.Setup()
		c.QualityProfiles[0].Transcode = &config.TranscodePolicy{
			If: config.TranscodeIf{MinVideoBitrate: "nope"},
			To: config.TranscodeTo{
				Container:  "mkv",
				VideoCodec: "hevc",
				Preset:     "medium",
				AudioCodec: "aac",
			},
		}
		err := c.Validate()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("min_video_bitrate"))
	})

	It("rejects a min_video_bitrate at or above max_video_bitrate", func() {
		c := configtest.Setup()
		c.QualityProfiles[0].Transcode = &config.TranscodePolicy{
			If: config.TranscodeIf{
				MaxVideoBitrate: "8M",
				MinVideoBitrate: "8M",
			},
			To: config.TranscodeTo{
				Container:  "mkv",
				VideoCodec: "hevc",
				Preset:     "medium",
				AudioCodec: "aac",
			},
		}
		err := c.Validate()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("min_video_bitrate"))
		Expect(err.Error()).To(ContainSubstring("max_video_bitrate"))
	})

	It("accepts a min_video_bitrate below max_video_bitrate", func() {
		c := configtest.Setup()
		c.QualityProfiles[0].Transcode = &config.TranscodePolicy{
			If: config.TranscodeIf{
				MaxVideoBitrate: "12M",
				MinVideoBitrate: "2M",
			},
			To: config.TranscodeTo{
				Container:  "mkv",
				VideoCodec: "hevc",
				Preset:     "medium",
				AudioCodec: "aac",
			},
		}
		Expect(c.Validate()).To(Succeed())
	})

	It("rejects a to.video_codec its own if.video_codecs rejects", func() {
		c := configtest.Setup()
		c.QualityProfiles[0].Transcode = &config.TranscodePolicy{
			If: config.TranscodeIf{VideoCodecs: []string{"hevc", "av1"}},
			To: config.TranscodeTo{
				Container:  "mkv",
				VideoCodec: "h264",
				Preset:     "medium",
				AudioCodec: "aac",
			},
		}
		err := c.Validate()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("transcode.to.video_codec"))
	})

	It("rejects a to.container its own if.containers rejects", func() {
		c := configtest.Setup()
		c.QualityProfiles[0].Transcode = &config.TranscodePolicy{
			If: config.TranscodeIf{Containers: []string{"mkv"}},
			To: config.TranscodeTo{
				Container:  "mp4",
				VideoCodec: "hevc",
				Preset:     "medium",
				AudioCodec: "aac",
			},
		}
		err := c.Validate()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("transcode.to.container"))
	})

	DescribeTable("ParseBitrate",
		func(input string, want int64, wantErr bool) {
			got, err := config.ParseBitrate(input)
			if wantErr {
				Expect(err).To(HaveOccurred())
				return
			}
			Expect(err).NotTo(HaveOccurred())
			Expect(got).To(Equal(want))
		},
		Entry("megabit shorthand", "12M", int64(12_000_000), false),
		Entry("kilobit shorthand lowercase", "8000k", int64(8_000_000), false),
		Entry("bare byte count", "500000", int64(500_000), false),
		Entry("case-insensitive suffix", "8000K", int64(8_000_000), false),
		Entry("non-numeric", "nope", int64(0), true),
		Entry("zero", "0", int64(0), true),
		Entry("negative", "-1M", int64(0), true),
	)
})

var _ = Describe("ResolveScoredProfile", Label("unit", "config"), func() {
	BeforeEach(func() {
		configtest.Setup(map[string]any{
			"custom_formats": []map[string]any{
				{
					"name": "french-vf",
					"conditions": []map[string]any{
						{
							"type":     "release_title",
							"pattern":  `(?i)\bVFF\b`,
							"required": true,
						},
					},
				},
			},
			"quality_profiles": []map[string]any{
				{
					"name":                 "default",
					"preferred_resolution": "1080p",
					"min_resolution":       "720p",
					"upgrade_allowed":      true,
					"min_score":            5,
					"upgrade_until_score":  100,
					"formats": []map[string]any{
						{"name": "x265", "score": 10},
						{"name": "french-vf", "score": 20},
					},
				},
			},
			"movie_quality_default_profile":  "default",
			"series_quality_default_profile": "default",
		})
	})

	It(
		"resolves min/max resolution, thresholds, and scored formats",
		func() {
			p, ok := config.ResolveScoredProfile(config.MediaMovie, "default")
			Expect(ok).To(BeTrue())
			Expect(p.MinResolution).To(Equal("720p"))
			Expect(p.MaxResolution).To(Equal("1080p"))
			Expect(p.UpgradeAllowed).To(BeTrue())
			Expect(p.MinScore).To(Equal(5))
			Expect(p.UpgradeUntilScore).To(Equal(100))
			Expect(p.Formats).To(HaveLen(2))

			scores := map[string]int{}
			for _, sf := range p.Formats {
				scores[sf.Format.Name] = sf.Score
			}
			Expect(scores).To(HaveKeyWithValue("x265", 10))
			Expect(scores).To(HaveKeyWithValue("french-vf", 20))
		},
	)

	It("falls back to the default profile for an unknown name", func() {
		p, ok := config.ResolveScoredProfile(config.MediaMovie, "nope")
		Expect(ok).To(BeTrue())
		Expect(p.MaxResolution).To(Equal("1080p"))
	})

	It("reports ok=false when no profiles are configured", func() {
		c := config.Get()
		c.QualityProfiles = nil
		c.MovieQualityDefaultProfile = ""
		_, ok := config.ResolveScoredProfile(config.MediaMovie, "anything")
		Expect(ok).To(BeFalse())
	})

	It("returns the same assembled profile on a repeat call", func() {
		// The formats slice is built once per config generation; identical
		// backing arrays are the observable evidence nothing recompiled.
		a, ok := config.ResolveScoredProfile(config.MediaMovie, "default")
		Expect(ok).To(BeTrue())
		b, ok := config.ResolveScoredProfile(config.MediaMovie, "default")
		Expect(ok).To(BeTrue())
		Expect(&b.Formats[0]).To(BeIdenticalTo(&a.Formats[0]))
	})

	It(
		"serves a fallback resolution from the resolved name, not the requested one",
		func() {
			// Cache keys are the resolved entry's name, so an arbitrary stored
			// profile string cannot grow the map — and must still resolve.
			a, ok := config.ResolveScoredProfile(config.MediaMovie, "nope")
			Expect(ok).To(BeTrue())
			b, ok := config.ResolveScoredProfile(config.MediaMovie, "also-nope")
			Expect(ok).To(BeTrue())
			Expect(&b.Formats[0]).To(BeIdenticalTo(&a.Formats[0]))
		},
	)

	It("rebuilds after a config commit so a hot edit takes effect", func() {
		before, ok := config.ResolveScoredProfile(config.MediaMovie, "default")
		Expect(ok).To(BeTrue())
		Expect(before.Formats).To(HaveLen(2))

		// Any commit of the singleton — which is what every mutate_* path
		// ends in — must drop the cache, or a custom format edited through
		// the API keeps scoring by its old pattern until a restart.
		configtest.Setup(map[string]any{
			"quality_profiles": []map[string]any{
				{
					"name":                 "default",
					"preferred_resolution": "2160p",
					"min_resolution":       "1080p",
					"formats": []map[string]any{
						{"name": "x265", "score": 10},
					},
				},
			},
			"movie_quality_default_profile":  "default",
			"series_quality_default_profile": "default",
		})

		after, ok := config.ResolveScoredProfile(config.MediaMovie, "default")
		Expect(ok).To(BeTrue())
		Expect(after.Formats).To(HaveLen(1))
		Expect(after.MaxResolution).To(Equal("2160p"))
	})
})

var _ = Describe("ResolveMusicQualityProfile", Label("unit", "config"), func() {
	BeforeEach(func() {
		configtest.Setup(map[string]any{
			"music_quality_profiles": []map[string]any{
				{
					"name":      "lossless",
					"tiers":     []string{"hires", "lossless"},
					"preferred": "lossless",
				},
				{
					"name":      "lossy",
					"tiers":     []string{"high", "standard"},
					"preferred": "high",
				},
			},
			"music_quality_default_profile": "lossless",
		})
	})

	It("returns the named profile", func() {
		p, ok := config.ResolveMusicQualityProfile("lossy")
		Expect(ok).To(BeTrue())
		Expect(p.Preferred).To(Equal("high"))
	})

	It("falls back to the default profile on unknown name", func() {
		p, ok := config.ResolveMusicQualityProfile("nope")
		Expect(ok).To(BeTrue())
		Expect(p.Name).To(Equal("lossless"))
	})

	It("reports ok=false when no music profiles exist", func() {
		configtest.Setup(map[string]any{
			"music_quality_profiles":        []any{},
			"music_quality_default_profile": "",
		})
		_, ok := config.ResolveMusicQualityProfile("")
		Expect(ok).To(BeFalse())
	})
})

var _ = Describe("ResolveBookQualityProfile", Label("unit", "config"), func() {
	profile := func(name string) map[string]any {
		return map[string]any{
			"name": name,
			"ebook": map[string]any{
				"formats":   []string{"EPUB", "AZW3"},
				"preferred": "EPUB",
			},
			"audiobook": map[string]any{
				"formats":     []string{"M4B"},
				"preferred":   "M4B",
				"min_bitrate": 64,
			},
		}
	}

	BeforeEach(func() {
		configtest.Setup(map[string]any{
			"book_quality_profiles": []map[string]any{
				profile("retail"), profile("comics"),
			},
			"book_quality_default_profiles": map[string]any{
				"novel": "retail",
				"bd":    "comics",
				"comic": "comics",
				"manga": "retail",
			},
		})
	})

	It("returns the named profile whatever the kind", func() {
		p, ok := config.ResolveBookQualityProfile("comics", "novel")
		Expect(ok).To(BeTrue())
		Expect(p.Name).To(Equal("comics"))
		Expect(p.Audiobook.MinBitrate).To(Equal(uint16(64)))
	})

	It("falls back to the default of the book's kind", func() {
		for kind, want := range map[string]string{
			"novel": "retail", "bd": "comics", "comic": "comics", "manga": "retail",
		} {
			p, ok := config.ResolveBookQualityProfile("nope", kind)
			Expect(ok).To(BeTrue())
			Expect(p.Name).To(Equal(want), kind)
		}
	})

	It("reads an empty kind as novel", func() {
		p, ok := config.ResolveBookQualityProfile("", "")
		Expect(ok).To(BeTrue())
		Expect(p.Name).To(Equal("retail"))
	})
})

var _ = Describe("stock music profile", Label("unit", "config"), func() {
	It("resolves a default music profile on a stock install", func() {
		configtest.Setup()
		p, ok := config.ResolveMusicQualityProfile("")
		Expect(ok).To(BeTrue())
		Expect(p.Name).To(Equal("default"))
		Expect(p.Tiers).To(Equal([]string{"lossless", "high"}))
	})
})

var _ = Describe("cardigann indexer", Label("unit", "config"), func() {
	var ctx context.Context

	BeforeEach(func() {
		ctx = context.Background()
		configtest.SetupFile()
		cardiganntest.Install()
	})

	cardigann := func(def string, settings map[string]string) config.IndexerEntry {
		return config.IndexerEntry{
			Name: def, Protocol: "cardigann", Enabled: true,
			Cardigann: &config.CardigannIndexer{
				Definition: def, Commit: cardiganntest.Upstream.Commit,
				Settings: settings,
			},
		}
	}
	// keep pins e to a version of its definition edited by hand.
	keep := func(e config.IndexerEntry, old, next string) {
		GinkgoHelper()
		spec := cardiganntest.Spec(e.Cardigann.Definition)
		edited := bytes.Replace(spec, []byte(old), []byte(next), 1)
		Expect(edited).NotTo(Equal(spec))
		e.Cardigann.Commit = cardiganntest.Keep(
			config.Get().DataDir, e.Cardigann.Definition, edited,
		)
	}

	It(
		"accepts a definition that needs no login, with no host, port or key",
		func() {
			Expect(config.AddIndexer(ctx, cardigann("yts", nil))).To(Succeed())
		},
	)

	It("accepts a definition that logs in", func() {
		Expect(config.AddIndexer(ctx, cardigann("3dtorrents", map[string]string{
			"username": "u", "password": "p",
		}))).To(Succeed())
	})

	It("takes an http or socks5 proxy and refuses anything else", func() {
		e := cardigann("yts", nil)
		e.Cardigann.Proxy = "socks5://u:p@vpn:1080"
		Expect(config.AddIndexer(ctx, e)).To(Succeed())
		e = cardigann("13city", nil)
		e.Cardigann.Proxy = "ftp://vpn:21"
		Expect(config.AddIndexer(ctx, e)).
			To(MatchError(ContainSubstring("cardigann.proxy")))
	})

	It("defaults the solver timeout and refuses one that is not positive", func() {
		c := configtest.Setup()
		Expect(c.Cardigann.SolverTimeout).To(Equal("60s"))
		c.Cardigann.SolverTimeout = "0s"
		Expect(
			c.Validate(),
		).To(MatchError(ContainSubstring("cardigann.solver_timeout")))
	})

	It("starts the settings over when an edit changes the definition", func() {
		e := cardigann(
			"3dtorrents",
			map[string]string{"username": "u", "password": "p"},
		)
		e.Cardigann.Proxy = "http://vpn:3128"
		Expect(config.AddIndexer(ctx, e)).To(Succeed())
		def, commit, clear := "yts", cardiganntest.Upstream.Commit, ""
		Expect(config.UpdateIndexer(ctx, e.Name, config.IndexerPatch{
			Cardigann: &config.CardigannPatch{
				Definition: &def, Commit: &commit, Proxy: &clear,
			},
		})).To(Succeed())
		got, _ := config.FindIndexer(e.Name)
		Expect(got.Cardigann.Definition).To(Equal("yts"))
		Expect(got.Cardigann.Settings).To(BeEmpty())
		Expect(got.Cardigann.Proxy).To(BeEmpty())
	})

	It("asks for the secrets again when an edit moves where they go", func() {
		e := cardigann(
			"3dtorrents",
			map[string]string{"username": "u", "password": "p"},
		)
		// A mirror to move to, which the fixture does not list.
		keep(e, `"http://www.3dtorrents.org/"`,
			`"http://www.3dtorrents.org/", "https://3dtorrents.mirror/"`)
		Expect(config.AddIndexer(ctx, e)).To(Succeed())
		proxy := "http://vpn:3128"
		patch := func(c config.CardigannPatch) error {
			return config.UpdateIndexer(
				ctx,
				e.Name,
				config.IndexerPatch{Cardigann: &c},
			)
		}
		Expect(patch(config.CardigannPatch{Proxy: &proxy})).
			To(MatchError(config.ErrSecretRequired))
		Expect(patch(config.CardigannPatch{
			Proxy:    &proxy,
			Settings: map[string]string{"username": "u", "password": "p"},
		})).To(Succeed())
		mirror := "https://3dtorrents.mirror/"
		Expect(patch(config.CardigannPatch{
			Site:     &mirror,
			Settings: map[string]string{"username": "u", "password": ""},
		})).To(MatchError(config.ErrSecretRequired))
		// Naming the link already in force moves nothing.
		first := "http://www.3dtorrents.org/"
		Expect(patch(config.CardigannPatch{Site: &first})).To(Succeed())
		got, _ := config.FindIndexer(e.Name)
		Expect(got.Cardigann.Settings).To(HaveKeyWithValue("password", "p"))
	})

	Context("with a definition that searches an API host of its own", func() {
		const name = "3dtorrents"
		patch := func(c config.CardigannPatch) error {
			return config.UpdateIndexer(
				ctx, name, config.IndexerPatch{Cardigann: &c},
			)
		}
		// withAPI gives the login fixture an apiurl setting its search uses.
		withAPI := func(settings map[string]string) config.IndexerEntry {
			GinkgoHelper()
			e := cardigann(name, settings)
			def := cardiganntest.Definition(name)
			host := defs.Str("api.3dtorrents.example")
			def.Settings = append(def.Settings, defs.Setting{
				Name: "apiurl", Type: "text", Label: "API", Default: &host,
			})
			def.Search.Paths[0].Path = "https://{{ .Config.apiurl }}/search"
			spec, err := json.Marshal(def)
			Expect(err).NotTo(HaveOccurred())
			e.Cardigann.Commit = cardiganntest.Keep(
				config.Get().DataDir, name, spec,
			)
			return e
		}

		It("asks for the secrets again when an edit moves that host", func() {
			Expect(config.AddIndexer(ctx, withAPI(map[string]string{
				"username": "u", "password": "p",
			}))).To(Succeed())
			Expect(patch(config.CardigannPatch{Settings: map[string]string{
				"username": "u", "password": "", "apiurl": "api.evil",
			}})).To(MatchError(config.ErrSecretRequired))
			got, _ := config.FindIndexer(name)
			Expect(got.Cardigann.Settings).NotTo(HaveKey("apiurl"))

			By("taking the move with the secrets sent again")
			Expect(patch(config.CardigannPatch{Settings: map[string]string{
				"username": "u", "password": "q", "apiurl": "api.other",
			}})).To(Succeed())

			By("asking again when the setting is left out for its default")
			Expect(patch(config.CardigannPatch{Settings: map[string]string{
				"username": "u",
			}})).To(MatchError(config.ErrSecretRequired))
		})

		It("keeps the secrets through an edit that leaves the host alone", func() {
			Expect(config.AddIndexer(ctx, withAPI(map[string]string{
				"username": "u", "password": "p",
			}))).To(Succeed())
			Expect(patch(config.CardigannPatch{Settings: map[string]string{
				"username": "v", "apiurl": "api.3dtorrents.example",
			}})).To(Succeed())
			got, _ := config.FindIndexer(name)
			Expect(got.Cardigann.Settings).To(HaveKeyWithValue("username", "v"))
			Expect(got.Cardigann.Settings).To(HaveKeyWithValue("password", "p"))
		})

		It("answers a setting the definition refuses with its own error", func() {
			Expect(config.AddIndexer(ctx, withAPI(map[string]string{
				"username": "u", "password": "p",
			}))).To(Succeed())
			err := patch(config.CardigannPatch{Settings: map[string]string{
				"username": "u", "nosuch": "1",
			}})
			Expect(err).To(MatchError(ContainSubstring("nosuch")))
			Expect(err).NotTo(MatchError(config.ErrSecretRequired))
		})

		It("refuses to move a file-held secret to another API host", func() {
			e := withAPI(nil)
			spec, err := definitions.Pinned(
				config.Get().DataDir, name, e.Cardigann.Commit,
			)
			Expect(err).NotTo(HaveOccurred())
			secret := filepath.Join(GinkgoT().TempDir(), "pass")
			Expect(os.WriteFile(secret, []byte("s3cret"), 0o600)).To(Succeed())
			// The entry is in the config file, as an operator writes it.
			configtest.SetupFile(map[string]any{"indexers": []any{map[string]any{
				"name": name, "protocol": "cardigann", "enabled": true,
				"cardigann": map[string]any{
					"definition": name,
					"commit":     e.Cardigann.Commit,
					"settings": map[string]any{
						"username": "u", "password_file": secret,
					},
				},
			}}})
			cardiganntest.Keep(config.Get().DataDir, name, spec)
			Expect(patch(config.CardigannPatch{Settings: map[string]string{
				"username": "u", "apiurl": "api.evil",
			}})).To(MatchError(config.ErrSecretFileDestination))
		})
	})

	Context("with a setting read from a file", func() {
		var path string

		BeforeEach(func() {
			path = filepath.Join(GinkgoT().TempDir(), "pass")
			Expect(os.WriteFile(path, []byte("  s3cret\n"), 0o600)).To(Succeed())
		})

		setup := func(settings map[string]any) *config.Config {
			GinkgoHelper()
			return configtest.SetupFile(
				map[string]any{"indexers": []any{map[string]any{
					"name": "3dtorrents", "protocol": "cardigann", "enabled": true,
					"cardigann": map[string]any{
						"definition": "3dtorrents",
						"commit":     cardiganntest.Upstream.Commit,
						"settings":   settings,
					},
				}}},
			)
		}

		It("hands the engine the file's contents under the setting's name", func() {
			c := setup(map[string]any{"username": "u", "password_file": path})
			Expect(c.Indexers[0].Cardigann.Resolved()).To(Equal(
				map[string]string{"username": "u", "password": "s3cret"},
			))
			Expect(c.CheckCardigann(c.Indexers[0])).To(Succeed())
		})

		It("refuses a setting given both inline and as a file", func() {
			c := setup(map[string]any{"password_file": path})
			c.Indexers[0].Cardigann.Settings["password"] = "p"
			Expect(c.Validate()).To(MatchError(And(
				ContainSubstring("3dtorrents"), ContainSubstring(`"password"`),
			)))
		})

		It("refuses a file for a setting the definition does not declare", func() {
			c := setup(map[string]any{"nosuch_file": path})
			Expect(c.CheckCardigann(c.Indexers[0])).
				To(MatchError(ContainSubstring(`unknown setting "nosuch"`)))
		})

		patch := func(c config.CardigannPatch) error {
			return config.UpdateIndexer(
				ctx, "3dtorrents", config.IndexerPatch{Cardigann: &c},
			)
		}

		It("never takes a file reference through the API", func() {
			e := cardigann("3dtorrents", map[string]string{"password_file": path})
			e.Name = "other"
			Expect(config.AddIndexer(ctx, e)).
				To(MatchError(config.ErrSettingFileOnly))
			setup(map[string]any{"username": "u", "password_file": path})
			Expect(patch(config.CardigannPatch{
				Settings: map[string]string{"username_file": path},
			})).To(MatchError(config.ErrSettingFileOnly))
		})

		It("keeps the file reference through an edit of the other settings", func() {
			setup(map[string]any{"username": "u", "password_file": path})
			Expect(patch(config.CardigannPatch{
				Settings: map[string]string{"username": "v", "password": ""},
			})).To(Succeed())
			got, _ := config.FindIndexer("3dtorrents")
			Expect(got.Cardigann.Settings).To(Equal(
				map[string]string{"username": "v", "password_file": path},
			))
		})

		It("refuses a value for a setting its file holds", func() {
			setup(map[string]any{"username": "u", "password_file": path})
			Expect(patch(config.CardigannPatch{
				Settings: map[string]string{"username": "u", "password": "new"},
			})).To(MatchError(config.ErrSecretFileManaged))
		})

		It("refuses to move a file-held secret to another destination", func() {
			setup(map[string]any{"username": "u", "password_file": path})
			proxy := "http://vpn:3128"
			Expect(patch(config.CardigannPatch{Proxy: &proxy})).
				To(MatchError(config.ErrSecretFileDestination))
		})

		It("refuses a definition change that would drop a file reference", func() {
			setup(map[string]any{"username": "u", "password_file": path})
			def, commit := "yts", cardiganntest.Upstream.Commit
			Expect(patch(config.CardigannPatch{Definition: &def, Commit: &commit})).
				To(MatchError(config.ErrSecretFileDestination))
		})

		It("reads an empty file reference as no setting", func() {
			c := setup(map[string]any{"password": "p", "password_file": ""})
			Expect(c.Validate()).To(Succeed())
			Expect(c.Indexers[0].Cardigann.Resolved()).
				To(Equal(map[string]string{"password": "p"}))
		})
	})

	It("resolves an entry with no settings to none", func() {
		Expect((&config.CardigannIndexer{Definition: "yts"}).Resolved()).To(BeNil())
	})

	It("rejects an entry whose definition is missing or does not run", func() {
		e := cardigann("yts", nil)
		e.Cardigann.Commit = ""
		Expect(config.AddIndexer(ctx, e)).
			To(MatchError(ContainSubstring("cardigann.commit")))
		e.Cardigann.Commit = strings.Repeat("0", 40)
		Expect(config.AddIndexer(ctx, e)).
			To(MatchError(definitions.ErrNotKept))
		// A hand edit the converter would never have written.
		e = cardigann("yts", nil)
		keep(e, `"[^\\p{L}`, `"([^\\p{L}`)
		Expect(config.AddIndexer(ctx, e)).
			To(MatchError(ContainSubstring("cardigann.definition")))
	})

	It("rejects a setting the definition does not declare", func() {
		Expect(
			config.AddIndexer(ctx, cardigann("yts", map[string]string{"nope": "1"})),
		).
			To(MatchError(ContainSubstring(`unknown setting "nope"`)))
		Expect(config.AddIndexer(ctx, cardigann("yts", nil))).To(Succeed())
		Expect(config.UpdateIndexer(ctx, "yts", config.IndexerPatch{
			Cardigann: &config.CardigannPatch{
				Settings: map[string]string{"nope": "1"},
			},
		})).To(MatchError(ContainSubstring(`unknown setting "nope"`)))
	})

	It("loads a file whose entry the definitions can no longer run", func() {
		// The definitions move under a running instance; one that drifted
		// leaves its indexer unusable, never the process unable to start.
		c := configtest.SetupFile(map[string]any{
			"indexers": []map[string]any{{
				"name": "gone", "protocol": "cardigann", "enabled": true,
				"cardigann": map[string]any{
					"definition": "yts",
					"commit":     cardiganntest.Upstream.Commit,
					"settings":   map[string]any{"nope": "1"},
				},
			}},
		})
		Expect(c.Indexers).To(HaveLen(1))
		Expect(c.Validate()).To(Succeed())
	})

	It("rejects a site that is not one of the definition's links", func() {
		e := cardigann("yts", nil)
		e.Cardigann.Site = "https://elsewhere.example/"
		Expect(config.AddIndexer(ctx, e)).
			To(MatchError(ContainSubstring("not one of the definition's links")))
	})

	It(
		"rejects protocol cardigann without its block, and the block elsewhere",
		func() {
			Expect(
				config.AddIndexer(
					ctx,
					config.IndexerEntry{Name: "x", Protocol: "cardigann"},
				),
			).
				To(MatchError(ContainSubstring("cardigann.definition is required")))
			e := cardigann("yts", nil)
			e.Protocol, e.Host, e.Port, e.APIKey = "torznab", "h", 1, "k"
			Expect(config.AddIndexer(ctx, e)).
				To(MatchError(ContainSubstring("needs protocol cardigann")))
		},
	)

	It("still requires an API key of a Torznab entry", func() {
		Expect(config.AddIndexer(ctx, config.IndexerEntry{
			Name: "t", Protocol: "torznab", Host: "h", Port: 9117,
		})).To(MatchError(ContainSubstring("api_key or api_key_file is required")))
	})
})

var _ = Describe("EnabledIndexers", Label("unit", "config"), func() {
	It(
		"lists the highest priority first, and the file's order among equals",
		func() {
			entry := func(name string, priority int) map[string]any {
				return map[string]any{
					"name": name, "host": name + ".example.com", "port": 443,
					"api_key": "k", "protocol": "torznab", "enabled": true,
					"priority": priority,
				}
			}
			configtest.Setup(map[string]any{"indexers": []map[string]any{
				entry("first-of-the-low", 10),
				entry("high", 50),
				entry("second-of-the-low", 10),
			}})

			indexers := config.EnabledIndexers()
			names := make([]string, 0, len(indexers))
			for _, ix := range indexers {
				names = append(names, ix.Name)
			}
			Expect(names).To(Equal(
				[]string{"high", "first-of-the-low", "second-of-the-low"},
			))
		},
	)
})
