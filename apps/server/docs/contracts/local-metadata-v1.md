# Local NFO metadata

`app.velvetproject.metadata.local-nfo` is an optional, independently versioned WASI parser. Its presence in the bundled source does not install or enable it. Administrators install and enable it explicitly in Plugins; no scans or imports start automatically.

In a scene editor's Metadata tab, Preview local NFO reads the NFO beside an available filesystem rendition. Import local metadata is a separate administrator command. It requires the digest returned by preview and rejects changed files or parser versions with409. An optional locationId selects a specific available file; otherwise canonical location order selects the first enabled, non-managed filesystem source.

Core opens the source through os.Root, reads media-basename.nfo or movie.nfo (512KiB maximum), and passes bounded XML to `local-metadata.v1` / `parse`. The plugin holds no network, source filesystem, credential or catalog capability. It returns at most six typed field claims and an optional poster basename. Directives, external entities, malformed/multiple documents, nesting above32 and more than20000tokens are rejected.

Supported fields are title, description (plot), release_date, studio, performers and tags/genres. Core stamps the observation time, authority and plugin/version/input-digest provenance. It uses the existing metadata claim resolution: manual title edits and field overrides win, relationships are additive and conflicting studio identities stay reviewable. Local evidence uses an outbound-disabled Core-defined JSON claim source; it cannot be enabled for outbound access without an endpoint. Accepted data remains after plugin disable or uninstall.

Posters are local JPEG, PNG or GIF basenames. Core independently validates the name, bounds reads to12MiB and image sides to10000pixels, and rejects source-root escapes. It tries the parser's poster, media-basename-poster.jpg, poster.jpg, poster.png and folder.jpg. No URL is fetched. Source files are unchanged; an immutable managed copy becomes an automatic artwork candidate. A manual artwork selection stays authoritative. A poster-storage failure returns applied metadata plus poster_import_failed so retry does not misrepresent a partial result.

The versioned administrator endpoint is POST /api/v1/libraries/{libraryId}/scenes/{sceneId}/local-metadata. Preview defaults to apply:false. Apply supplies apply:true, locationId and expectedDigest.
