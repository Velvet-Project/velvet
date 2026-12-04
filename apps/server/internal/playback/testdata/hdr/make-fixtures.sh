#!/bin/sh
# Builds synthetic HDR fixtures (dev-only: ffmpeg with libx265, python3).
# x265 here has no HDR10+ build, so hdr10plus.mp4 gets a hand-built ST 2094-40 T.35 SEI injected per frame.
set -eu
cd "$(dirname "$0")"
if ! ffmpeg -hide_banner -encoders 2>/dev/null | grep -q libx265; then
	echo "make-fixtures.sh: ffmpeg with libx265 is required" >&2
	exit 1
fi
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
base='-hide_banner -loglevel error -y -f lavfi -i testsrc2=size=320x180:rate=24 -t 1 -c:v libx265 -pix_fmt yuv420p10le -tag:v hvc1'
md='master-display=G(13250,34500)B(7500,3000)R(34000,16000)WP(15635,16450)L(10000000,1):max-cll=1000,400'
# shellcheck disable=SC2086
ffmpeg $base -x265-params "log-level=error:repeat-headers=1:colorprim=bt2020:transfer=smpte2084:colormatrix=bt2020nc:hdr10=1:$md" \
	-vf setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc hdr10.mp4
# shellcheck disable=SC2086
ffmpeg $base -x265-params "log-level=error:repeat-headers=1:colorprim=bt2020:transfer=arib-std-b67:colormatrix=bt2020nc" \
	-vf setparams=color_primaries=bt2020:color_trc=arib-std-b67:colorspace=bt2020nc hlg.mp4
cat > "$work/inj.py" <<'PY'
import sys
class BW:
    def __init__(s): s.b=[]
    def put(s,v,n):
        for i in range(n-1,-1,-1): s.b.append((v>>i)&1)
    def bytes(s):
        b=s.b[:]
        while len(b)%8: b.append(0)
        return bytes(int(''.join(map(str,b[i:i+8])),2) for i in range(0,len(b),8))
w=BW()
w.put(0xB5,8); w.put(0x003C,16); w.put(1,16)   # country, provider, oriented code
w.put(4,8); w.put(1,8)                          # application id, version
w.put(1,2)                                      # num_windows
w.put(4000,27)                                  # targeted_system_display_maximum_luminance
w.put(0,1)                                      # actual peak lum flag
for v in (50000,40000,30000): w.put(v,17)       # maxscl
w.put(20000,17)                                 # average_maxrgb
w.put(1,4); w.put(50,7); w.put(10000,17)        # 1 percentile
w.put(0,10)                                     # fraction_bright_pixels
w.put(0,1)                                      # mastering_display_actual_peak_luminance_flag
w.put(0,1)                                      # tone_mapping_flag
w.put(0,1)                                      # color_saturation_mapping_flag
pl=w.bytes()
sei=bytes([5 if False else 4, len(pl)])+pl     # payloadType 4 (T.35), size
sei+=b'\x80'
def epb(d):
    o=bytearray(); z=0
    for c in d:
        if z>=2 and c<=3: o.append(3); z=0
        o.append(c); z=z+1 if c==0 else 0
    return bytes(o)
nal=b'\x00\x00\x00\x01'+bytes([39<<1,1])+epb(sei)
data=open(sys.argv[1],'rb').read()
import re
starts=[m.start() for m in re.finditer(b'\x00\x00\x01',data)]
out=bytearray(); prev=0; first=True; lastvcl=False
# split on start codes
pos=[(m.start()) for m in re.finditer(b'\x00\x00\x01',data)]
pos.append(len(data))
out+=data[:pos[0]]
frame_has_sei=False
for i in range(len(pos)-1):
    nalb=data[pos[i]:pos[i+1]]
    t=(nalb[3]>>1)&0x3f
    if t<32 and nalb[5]&0x80:   # first_slice_segment_in_pic_flag
        out+=nal
    out+=nalb
open(sys.argv[2],'wb').write(out)
PY
# shellcheck disable=SC2086
ffmpeg $base -x265-params "log-level=error:repeat-headers=1:bframes=0:colorprim=bt2020:transfer=smpte2084:colormatrix=bt2020nc:hdr10=1:$md" -f hevc "$work/in.hevc"
python3 -I "$work/inj.py" "$work/in.hevc" "$work/out.hevc"
ffmpeg -hide_banner -loglevel error -y -f hevc -framerate 24 -i "$work/out.hevc" -c copy -tag:v hvc1 hdr10plus.mp4
