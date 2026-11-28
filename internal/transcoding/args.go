package transcoding

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/ffmpeg"
)

var encoders = map[string]string{
	"h264": "libx264",
	"hevc": "libx265",
	"av1":  "libsvtav1",
}

// svtPresets maps the policy's x264/x265 preset names onto SVT-AV1's numeric
// ladder. libsvtav1 takes `-preset <int>` (-2..13) and rejects a name outright,
// so every av1 job failed at the first frame until this existed. The names stay
// the config's surface because they are the only spelling shared by the three
// encoders; higher SVT numbers are faster, which is why the table runs the
// other way from how it reads.
var svtPresets = map[string]string{
	"ultrafast": "12",
	"superfast": "11",
	"veryfast":  "10",
	"faster":    "9",
	"fast":      "8",
	"medium":    "7",
	"slow":      "5",
	"slower":    "4",
	"veryslow":  "3",
}

// BuildArgs assembles the ffmpeg invocation. action is ActionRemux or
// ActionTranscode. HDR video never reaches ActionTranscode (Evaluate exempts
// it), so no HDR metadata forwarding is needed. hw is the probed backend or
// nil for software; it is used only when it carries the policy's codec.
func BuildArgs(
	in, out string,
	info *ffmpeg.Info,
	pol config.TranscodePolicy,
	action Action,
	hw *HW,
) []string {
	args := []string{
		"-hide_banner",
		"-nostats",
		"-progress",
		"pipe:1",
		"-y",
	}
	hwEnc := ""
	if action == ActionTranscode && hw != nil {
		hwEnc = hw.Encoders[pol.To.VideoCodec]
	}
	if hwEnc != "" {
		args = append(args, "-vaapi_device", hw.Device)
	}
	args = append(args, "-i", in)
	// mp4 takes video and audio only. `-map 0` hands the muxer the source's
	// subtitle and attachment streams too, and mp4 refuses SRT/ASS/PGS and font
	// attachments outright — which is most mkv sources, so an mp4 target would
	// fail on nearly everything it is pointed at. mkv keeps the whole file, less
	// what Matroska has no form for and its muxer refuses: an mp4's data
	// streams (the timecode track, QuickTime chapter text) are left out, and
	// its mov_text subtitles become SRT (subtitleArgs).
	mkv := pol.To.Container != "mp4"
	if mkv {
		args = append(args, "-map", "0", "-map", "-0:d")
	} else {
		args = append(args, "-map", "0:v", "-map", "0:a")
	}

	if action == ActionRemux {
		args = append(args, "-c", "copy")
		if mkv {
			args = append(args, subtitleArgs(info)...)
		}
		return append(args, out)
	}

	passthroughSet := make(map[string]bool, len(pol.To.AudioPassthrough))
	for _, codec := range pol.To.AudioPassthrough {
		passthroughSet[strings.ToLower(codec)] = true
	}

	if hwEnc != "" {
		args = append(args, hwVideoArgs(hwEnc, hw, info, pol.To)...)
	} else {
		args = append(args, swVideoArgs(pol.To)...)
	}
	for i, codec := range info.AudioCodecs {
		if passthroughSet[strings.ToLower(codec)] {
			args = append(args, fmt.Sprintf("-c:a:%d", i), "copy")
		} else {
			args = append(args, fmt.Sprintf("-c:a:%d", i), pol.To.AudioCodec)
		}
	}
	if pol.To.Container == "mkv" {
		args = append(args, "-c:s", "copy", "-c:t", "copy")
		args = append(args, subtitleArgs(info)...)
	}
	return append(args, out)
}

// subtitleArgs overrides the copy of each subtitle stream Matroska cannot hold
// as it is. mov_text is mp4's own text format: nearly every mp4 with subtitles
// carries it, and copied into mkv it fails the mux of the whole file. It is
// text, so SRT loses nothing but styling. The overrides follow the blanket
// copy on the command line, where the later, more specific option wins.
func subtitleArgs(info *ffmpeg.Info) []string {
	if info == nil {
		return nil
	}
	var args []string
	for i, codec := range info.SubCodecs {
		if codec == "mov_text" {
			args = append(args, fmt.Sprintf("-c:s:%d", i), "srt")
		}
	}
	return args
}

func swVideoArgs(to config.TranscodeTo) []string {
	args := []string{"-c:v", encoders[to.VideoCodec]}
	// 0 is "unset", not a CRF of zero: passing -crf 0 asks for a near-lossless
	// encode, so a policy that omits the key would produce a file larger than
	// the one it replaced. Omitting the flag is what leaves the encoder's own
	// default in force.
	if to.CRF != 0 {
		args = append(args, "-crf", strconv.Itoa(int(to.CRF)))
	}
	preset := to.Preset
	if to.VideoCodec == "av1" {
		if n, ok := svtPresets[preset]; ok {
			preset = n
		}
	}
	return append(args, "-preset", preset)
}

// hwVideoArgs decodes in software and uploads frames to the device: it works
// on every source codec, and the encoder is where the time goes. The upload
// format decides the output depth, so a 10-bit source goes up as p010 when the
// device can take it, as the software encoders keep the depth on their own;
// h264 has no 10-bit VAAPI profile and always lands at 8 bits. CRF is handed
// to the encoder as a constant QP, which is the closest VAAPI has to it, and 0
// stays "unset" as on the software path.
func hwVideoArgs(
	enc string,
	hw *HW,
	info *ffmpeg.Info,
	to config.TranscodeTo,
) []string {
	upload := "nv12"
	var profile []string
	if info.TenBit && hw.TenBit && to.VideoCodec != "h264" {
		upload = "p010"
		if to.VideoCodec == "hevc" {
			profile = []string{"-profile:v", "main10"}
		}
	}
	args := []string{"-vf", "format=" + upload + ",hwupload", "-c:v", enc}
	args = append(args, profile...)
	if to.CRF != 0 {
		args = append(args, "-rc_mode", "CQP", "-qp", strconv.Itoa(int(to.CRF)))
	}
	if level, ok := vaapiLevels[to.Preset]; ok {
		args = append(args, "-compression_level", level)
	}
	return args
}
