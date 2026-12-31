Synthetic 2-second 160x90 transport stream with HE-AAC sound, made from lavfi testsrc2 and anoisesrc only; no real media.
Rebuild on macOS (dev-only; `aac_at` is Apple's encoder, FFmpeg's own cannot make HE-AAC):

```sh
ffmpeg -y -f lavfi -i testsrc2=size=160x90:rate=25:duration=2 -f lavfi -i "anoisesrc=r=48000:d=2:a=0.3:seed=7" \
  -c:v libx264 -preset veryslow -crf 45 -g 25 -keyint_min 25 -sc_threshold 0 -pix_fmt yuv420p \
  -ac 2 -c:a aac_at -profile:a 4 -b:a 32k -fflags +bitexact -flags:v +bitexact -flags:a +bitexact he-aac.ts
```
