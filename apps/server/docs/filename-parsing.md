# Filename parsing

Velvet's filename parser is a deterministic, offline evidence parser. It does not contact metadata
providers and does not treat a filename as authority. Provider matching consumes the resulting
identity later.

## Newly found videos

During an active library scan, open Scenes or Films with filters cleared. **Newly found**
lists new video files as discovery saves them. Mixed locations appear under Scenes until
inspection. Search matches the filename, including studio and performer names when present.
The server keeps directory names private.

For a name like `Studio - 2026-06-03 - Alex & Bo - Mountain Walk.mp4`, the library can
show **Mountain Walk**, the studio, date and names before it reads the video. The scanner
also recognizes numbered dates such as `123-2026.06.03-Mountain Walk.mp4` and strips
paired VR layout suffixes such as `_8K_180x180_3dh` from display titles. These hints
create no provider matches, performer records or playback settings.

**Play** moves the file ahead of ordinary pending checks. Reads already in progress
finish first. Once verification and media inspection resolve the catalog entry, Velvet
opens the usual player. A duplicate can open an existing title. **Stop waiting** keeps
the scan running and prevents the player from opening automatically.

## Versioned boundary

The built-in parser is `velvet-filename` version `2.1.0`. A parse returns:

- canonical title and confidence;
- date or release year;
- series, season, episode range, absolute episode, and episode title;
- explicit studio, performer, and tag values from the delimited convention;
- edition, part, disc, release group, release flags, checksums, and provider identifiers;
- resolution, dimensions, frame rate, source, service, codecs, profiles, HDR, bit depth, audio,
  subtitles, languages, VR projection, stereo layout, eye order, lens profile, and duration hints;
- every classified token, ambiguity, truncation state, and excerpt/content hint.

Parsing is bounded to 4,096 input runes, 256 tokens, and a 500-rune proposed title.
Release-year recognition uses a grammar-fixed 1888–2035 range rather than the system clock, so the
same bytes produce the same evidence for the lifetime of parser version 2.

Server integrations can construct an immutable parser with ordered, versioned `Profile`
implementations. The built-in absolute-episode and delimited-scene profiles use that same seam.
Installable extensions do not register mutable in-process code: they publish their versioned
evidence through the assisted-proposal boundary for review.

## Grammar precedence

1. Absolute-episode releases such as `[Group] Series - 28 (1080p) [checksum]`.
2. Explicit scene names such as
   `Studio - 2026-08-10 - Alice & Bob - Title [Featured, VR]`.
3. General movie, episode, Plex/Jellyfin, and release naming.
4. A conservative plain-title fallback.

Technical-looking words are not removed when they are the only plausible title. For example,
`4K.mp4`, `Heat.mkv`, and the first `1917` in `1917.2019.1080p.mkv` remain titles. Conflicting
years, resolutions, and codecs are returned as ambiguities and lower confidence instead of being
silently hidden.

## Catalog authority

New scanner-managed scenes may use the parsed canonical title. Existing scenes use an immutable
assisted-curation preview. Operator edits, metadata overrides, provider aliases, and rejected
assisted claims remain authoritative and are never overwritten by a parser run.
