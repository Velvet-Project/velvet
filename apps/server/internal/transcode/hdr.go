package transcode

import "strconv"

// hdrRung is the planner's HDR choice: as is, the Dolby Vision base layer, or a tone map.
type hdrRung struct {
	delivered      string
	strip, toneMap bool
}

func resolveHDR(source Source, client Client) hdrRung {
	format := normalize(source.HDRFormat)
	switch {
	case format == "" || format == "sdr":
		return hdrRung{delivered: "sdr"}
	case format != DolbyVision:
		if hdrListed(client, format) {
			return hdrRung{delivered: format}
		}
	case dolbyVisionAsIs(source, client):
		return hdrRung{delivered: DolbyVision}
	case !dolbyVisionStrippable(source.VideoCodec):
		// FFmpeg strips only HEVC and AV1, so another codec (profile 9 is H.264) is tone-mapped.
	default:
		if base := baseLayerFormat(source); base == "sdr" || base != "" && hdrListed(client, base) {
			return hdrRung{delivered: base, strip: true}
		}
	}
	return hdrRung{delivered: "sdr", toneMap: true}
}

// dolbyVisionStrippable reports whether FFmpeg can strip Dolby Vision from codec, and so tag it hvc1/av01.
func dolbyVisionStrippable(codec string) bool {
	return normalize(codec) == "av1" || VideoCodecMatches(codec, CodecHEVC)
}

func hdrListed(client Client, format string) bool {
	return contains(client.HDRFormats, format) && !contains(client.HDRBlocked, format)
}

// DolbyVisionKey is how a client lists a profile (dolby_vision_8 for 8.x); empty when unknown.
func DolbyVisionKey(profile int64) string {
	if profile <= 0 {
		return ""
	}
	return DolbyVision + "_" + strconv.FormatInt(profile, 10)
}

// PlaysEveryDolbyVisionProfile reports whether formats name every profile, so an unknown one changes nothing.
func PlaysEveryDolbyVisionProfile(formats []string) bool {
	for _, key := range []string{DolbyVisionProfile5, DolbyVisionProfile7, DolbyVisionProfile8, DolbyVisionProfile10} {
		if !contains(formats, key) {
			return false
		}
	}
	return true
}

func dolbyVisionAsIs(source Source, client Client) bool {
	if contains(client.HDRBlocked, DolbyVision) {
		return false // a report stored before profiles were named
	}
	profile := source.DolbyVisionProfile
	if profile <= 0 {
		// Unknown: it may be 5 or 7, so only a client that plays every profile gets it as is.
		return PlaysEveryDolbyVisionProfile(client.HDRFormats) &&
			!contains(client.HDRBlocked, DolbyVisionProfile5) && !contains(client.HDRBlocked, DolbyVisionProfile7) &&
			!contains(client.HDRBlocked, DolbyVisionProfile8) && !contains(client.HDRBlocked, DolbyVisionProfile10)
	}
	key := DolbyVisionKey(profile)
	if contains(client.HDRBlocked, key) {
		return false
	}
	if contains(client.HDRFormats, key) {
		return true
	}
	// A bare dolby_vision covers single-layer 8, 9 and 10 whose base layer degrades safely.
	return contains(client.HDRFormats, DolbyVision) && (profile == 8 || profile == 9 || profile == 10) &&
		baseLayerFormat(source) != ""
}

// baseLayerFormat is what a Dolby Vision base layer plays as (hdr10, hlg or sdr); empty if none or disagreeing.
func baseLayerFormat(source Source) string {
	if source.DolbyVisionProfile <= 0 || source.DolbyVisionProfile == 5 {
		return ""
	}
	transfer := normalize(source.Transfer)
	switch source.DolbyVisionCompatibility {
	case 1, 6:
		if transfer == "smpte2084" {
			return "hdr10"
		}
	case 4:
		if transfer == "arib-std-b67" {
			return "hlg"
		}
	case 2:
		if transfer != "" && transfer != "smpte2084" && transfer != "arib-std-b67" {
			return "sdr"
		}
	}
	return ""
}

// noBaseLayer reports a Dolby Vision source whose pixels have no standard base layer (profile 5, or a known profile with compatibility 0).
func noBaseLayer(source Source) bool {
	return normalize(source.HDRFormat) == DolbyVision &&
		(source.DolbyVisionProfile == 5 || source.DolbyVisionProfile > 0 && source.DolbyVisionCompatibility == 0)
}

// reencodeHDR is the format a re-encode keeps as Main10, or "" when it must tone-map.
func reencodeHDR(source Source, client Client, rung hdrRung) string {
	if rung.toneMap || rung.delivered == "sdr" || !client.HEVCHDR {
		return ""
	}
	format := rung.delivered
	if format == DolbyVision {
		format = baseLayerFormat(source)
	}
	if (format == "hdr10" || format == "hlg") && hdrListed(client, format) {
		return format
	}
	return ""
}

// HDRDisplayKey names what source is delivered to client as (hdr10, hlg, a profile key; empty for SDR).
func HDRDisplayKey(source Source, client Client) string {
	delivered := resolveHDR(source, client).delivered
	if plan, ok := Resolve(source, client); ok {
		delivered = DeliveredHDR(plan)
	}
	switch delivered {
	case "sdr", "":
		return ""
	case DolbyVision:
		if key := DolbyVisionKey(source.DolbyVisionProfile); key != "" {
			return key
		}
		return DolbyVision
	default:
		return delivered
	}
}

// IdentityPlan is plan as a generated asset's identity hashes it: fields an unchanged output never needed are left out.
func IdentityPlan(plan Plan) Plan {
	plan.ColorWarning = false // it changes no output
	if plan.StripDolbyVision || plan.DeliveredHDRFormat == DolbyVision {
		return plan
	}
	legacy := plan
	legacy.DeliveredHDRFormat, legacy.DolbyVisionProfile, legacy.DolbyVisionCompatibility = "", 0, 0
	if DeliveredHDR(legacy) != plan.DeliveredHDRFormat && plan.DeliveredHDRFormat != "" {
		return plan
	}
	return legacy
}

// DeliveredHDR is a plan's delivered HDR format, derived for plans stored before it was recorded.
func DeliveredHDR(plan Plan) string {
	if plan.DeliveredHDRFormat != "" {
		return plan.DeliveredHDRFormat
	}
	if format := normalize(plan.HDRFormat); format != "" && !plan.ToneMapHDR {
		return format
	}
	return "sdr"
}
