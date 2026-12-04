#!/bin/sh
# Builds synthetic Dolby Vision fixtures (dev-only tools: ffmpeg with libx265, dovi_tool, MP4Box).
set -eu
cd "$(dirname "$0")"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
encode() { # $1 transfer (unspecified: no color signaled), $2 output
	if [ "$1" = unspecified ]; then
		ffmpeg -hide_banner -loglevel error -y -f lavfi -i testsrc2=size=320x180:rate=24 -t 1 \
			-c:v libx265 -pix_fmt yuv420p10le -x265-params "log-level=error:repeat-headers=1" -f hevc "$2"
		return
	fi
	ffmpeg -hide_banner -loglevel error -y -f lavfi -i testsrc2=size=320x180:rate=24 -t 1 \
		-c:v libx265 -pix_fmt yuv420p10le -x265-params "log-level=error:repeat-headers=1:colorprim=bt2020:transfer=$1:colormatrix=bt2020nc" \
		-color_primaries bt2020 -color_trc "$1" -colorspace bt2020nc -f hevc "$2"
}
rpu() { # $1 profile (5, 8.1, 8.4), $2 output
	printf '{"cm_version":"V40","length":24,"profile":"%s","level6":{"max_display_mastering_luminance":1000,"min_display_mastering_luminance":1,"max_content_light_level":1000,"max_frame_average_light_level":400}}' "$1" > "$work/rpu.json"
	dovi_tool generate -j "$work/rpu.json" -o "$2"
}
make_fixture() { # $1 transfer, $2 profile, $3 MP4Box dvp, $4 output
	encode "$1" "$work/bl.hevc"
	rpu "$2" "$work/rpu.bin"
	dovi_tool inject-rpu -i "$work/bl.hevc" --rpu-in "$work/rpu.bin" -o "$work/dv.hevc"
	MP4Box -quiet -add "$work/dv.hevc:dvp=$3" -new "$4"
}
make_fixture smpte2084 5 5 dv5.mp4
make_fixture unspecified 5 5 dv5-unspecified.mp4
make_fixture smpte2084 8.1 8.1 dv81.mp4
make_fixture arib-std-b67 8.4 8.4 dv84.mp4
