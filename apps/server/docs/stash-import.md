# Import from Stash

Start with a new Velvet installation and bring your collection over from Stash. You do not need
a Velvet backup. Velvet can connect to Stash `v0.31.1`, `v0.32.0` or `v0.32.1`, or read the JSON
export ZIP of one of them. Other versions are refused with a message that names yours. Neither
method changes your Stash installation or moves, copies, or deletes your media files.

## Connect to Stash

1. Install Velvet and add the locations that contain your existing media, following the
   [install guide](../../../docs/install.md). Velvet must be able to read those files.
2. Sign in as an administrator. Open **Administration → Advanced → Migrate from Stash**.
3. Choose **Connect to Stash**. Enter the Stash address and the API key from Stash's own
   settings, then press **Test connection**. A StashDB or ThePornDB key will not work here.
   The address must be reachable from Velvet Server, which may see a different address from
   your browser. Velvet adds `/graphql` automatically.
4. Under **Media folders**, match each Stash folder to the Velvet location containing those
   same files. The folder names may differ between the two applications. Use a relative
   prefix when the files are inside a subfolder of the Velvet location.
5. Preview the import. Review the changes, missing references, ambiguous matches and items
   that cannot be imported before applying it.
6. Apply the reviewed preview. If you change the connection or folder mappings, make a new
   preview first.

The connection imports scenes, performers, studios, tags, groups and their media-file links.
The preview counts what stays behind: scenes without a title in Stash, which neither method
imports, and markers. To bring markers along, import the export ZIP instead of connecting.
Add missing titles in Stash before you import: a later import can repeat the first one, but it
can't add to it. Velvet then changes nothing and says so.
The import keeps existing provider IDs. Velvet can check imported titles for missing ThePornDB IDs
and imported films for missing TMDB IDs when those providers are enabled. Classify movie
locations as **Films** before import to include those titles in TMDB discovery. Keep Stash available until you have checked the result in
Velvet, including opening and playing a few imported scenes.

After import, [create a Velvet backup](../../../docs/install.md#backups-and-restore) to protect
the library you have set up. A Stash export and a Velvet backup serve different purposes.

## Use an export ZIP

Choose **Upload export ZIP** in the same panel when you need the offline import path. This
method reads Stash's JSON export; it never opens a Stash database or calls a Stash endpoint.

The ZIP must keep Stash's standard `scenes/`, `performers/`, `studios/`, `tags/`, `movies/`,
`files/`, `images/`, and `galleries/` layout. It must also contain `velvet-manifest.json`:

```json
{
  "stashVersion": "v0.32.1",
  "localIds": {
    "scenes/example.abcd.json": "123",
    "performers/example.json": "456"
  }
}
```

`stashVersion` must be the version that made the export.

Export the numeric IDs into `localIds` before retiring Stash: its JSON filenames do not reliably
retain them. Velvet uses them only as namespaced aliases such as `stash:old-home:scene`; canonical Velvet IDs
remain stable UUIDs derived from the deployment namespace and exported identity.

Always call the plan endpoint first. It reports every create, association, explicit path remap,
ambiguity, exclusion, and unsupported value without mutation. Applying the same archive again is
idempotent and resumes a partially completed image/gallery phase. Source roots must be mapped to an
existing Velvet library source and a source-relative target prefix. Host roots are never persisted
in the portable catalog.

The import request is bounded to a 64 MiB ZIP, 100,000 entries, 8 MiB per entry, and 256 MiB expanded.
Embedded artwork is reported for review rather than interpreted as a generated-cache filename.
Funscript file records are handed back to the normal scanner so the concrete rendition binding and
validation rules remain identical to native Velvet discovery.
