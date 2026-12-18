# Velvet 0.5.0 beta release notes

0.5.0 is the final planned beta series before 1.0.0. Use a published beta tag from [Releases](https://github.com/Velvet-Project/velvet/releases) for installation.

## Changes in 0.5.0-beta.1

- The shared video filter includes Verticals. Home and Scenes use a denser portrait grid in this view. The mixed Home feed keeps a separate Verticals shelf.
- The player starts loading the opening playlist during setup and can reuse a prepared stream for a later resume point. Startup still depends on storage, network and encoder availability.
- Administrators can retry failed fingerprint jobs by failure reason and check which jobs are still deferred.

## Playback and browsing

- Portrait scenes keep their shape in the mini-player when you scroll or leave the page. VR playback docks in a flat view and restores the selected view on return.
- The web player reuses the first ready VR master playlist where supported. The gateway compresses eligible playlists, and the server prioritizes source reads when playback starts or resumes.
- Film, vertical and VR badges stay readable longer during hover previews. Scene cards use consistent actions across browsing surfaces.
- Media inspection, playback and preview generation skip attached cover images when selecting video. Existing entries showing PNG or MJPEG at 90,000 fps may need reinspection. Check the actual video stream before changing a catalog entry.
- The server reclaims abandoned playback files and retires generated assets to reduce storage pressure.

## Updating from 0.4.0-beta.2

1. Record the running image versions. Follow [Backups and restore](install.md#backups-and-restore) and verify the backup in a separate installation. Keep the original media and encryption keys safe.
2. Check available disk space and any local image overrides. The Compose default keeps PostgreSQL on major version 17 and updates the PostgreSQL and data-init image digests. Refresh any local VELVET_POSTGRES_IMAGE and VELVET_INIT_IMAGE overrides from the new Compose file. Install the matching server and web images using [Later updates](install.md#later-updates).
3. Check service health, [catalog counts](catalog-health-and-clips.md), saved positions and collection entries. Play a direct file and a converted file. Seek, pause, reopen and verify resume. Check a portrait video and a VR title if available.
4. If rollback is necessary, stop writes and restore the matching data, configuration and previous images in isolation. Verify the restored installation before switching traffic back.
