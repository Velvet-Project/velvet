# Velvet 0.7.0-beta.1 release notes

This beta updates Velvet Server, the web app and remote transcode workers. Native apps ship separately.

## Before you update

For a new installation, follow [Install Velvet](install.md).

- **Check the data disk before updating.** If the library opens empty afterward, [stop Velvet and check the mount](install.md#if-the-library-opens-empty) before scanning or importing.
- **Check TMDB settings.** With outbound access and **Full refresh** enabled, the bundled TMDB plugin can search TMDB once by name for each new performer without a TMDB link. If there is no match, Velvet waits for you to request another search. An explicit library refresh with TMDB selected can also send names under **On interest**. Viewing a performer or playing a scene does not start a lookup. See [metadata setup](install.md#7-open-velvet-and-add-your-media).
- **External PostgreSQL** users should run PostgreSQL 15 or newer. With `sslmode=verify-ca` and no root certificate configured, the database driver now also checks the host name. Check that the certificate covers the host name in your connection settings. See [external PostgreSQL](../apps/server/docs/deployment.md#using-an-external-postgresql).
- **Upgrade the server, web app and workers together.** Set `VELVET_VERSION=v0.7.0-beta.1` on each host and check image overrides. Workers still use protocol 4. Keep your existing keys.

### From 0.6.0-beta.1

There is no new core database migration since 0.6.0-beta.1. Choose a quiet time. Stop writes and keep a tested, protected copy of the database, extension directory (including hidden files), Compose configuration, `.env` and original keys. Follow [Later updates](install.md#later-updates) with `version=v0.7.0-beta.1`. If you still use Alpine for the bundled database, use the migration below.

To roll back, stop the updated services. Restore the matching snapshots, settings and keys together, check out your previous tag and run the previous images on every host. Changes made since the snapshot will be lost.

### From an earlier beta or a bundled database still on Alpine

Read the [0.6 upgrade notes](https://github.com/Velvet-Project/velvet/blob/v0.6.0-beta.1/docs/release-0.6.0.md) for background. Use the steps below for 0.7. The rollback examples assume your previous release was `v0.5.0-beta.1`. Substitute the version you actually ran.

- **There is no way back without a copy.** Servers from before 0.6 cannot open the migrated database. Before you change the checkout or `VELVET_VERSION`, choose your case. All three use the steps in [Bundled PostgreSQL upgrade from Alpine to Debian](install.md#bundled-postgresql-upgrade-from-alpine-to-debian), which include the update itself. The copies you make after stopping Velvet are your way back. Velvet's own backup is an extra for small libraries. Skip it if you have more than about 5,000 scenes, a large number of images, or less than 6 GB of free memory.
  - **Bundled database on Alpine:** follow all the steps, starting with the two folders.
  - **Bundled database, already on Debian:** set the two folders, then follow steps 1 to 3. Copy the stopped database with the following commands. If you see `Database copied`, go on with steps 6 and 8.

    ```sh
    : "${data:?set data and old first}" "${old:?set data and old first}" &&
      test ! -e "$old/postgres" &&
      docker compose stop postgres &&
      sudo cp -a "$data/postgres" "$old/postgres" &&
      echo "Database copied"
    ```

  - **External database:** set the two folders, then follow steps 1 to 3. Make a dump with your own tools, then go on with steps 6 and 8.
- **To go back,** run this from `deploy/compose`, with your own folders and your old version. Everything done since the update is lost. You need free space for one more copy of the database and plugin data.

  ```sh
  data="/srv/velvet/data"
  old="/srv/velvet/before-0.7"
  ```

  ```sh
  : "${data:?set data and old first}" "${old:?set data and old first}" &&
    docker compose down &&
    sudo mkdir -m 700 "$old/after-update" &&
    sudo mv "$data/postgres" "$data/extensions" "$old/after-update/" &&
    sudo cp -a "$old/postgres" "$old/extensions" "$data/" &&
    cp -p "$old/env" .env &&
    git checkout v0.5.0-beta.1 &&
    docker compose up -d --wait
  ```

  With an external database, restore the extension directory and settings as follows.

  ```sh
  : "${data:?set data and old first}" "${old:?set data and old first}" &&
    docker compose down &&
    sudo mkdir -m 700 "$old/after-update" &&
    sudo mv "$data/extensions" "$old/after-update/" &&
    sudo cp -a "$old/extensions" "$data/" &&
    cp -p "$old/env" .env &&
    git checkout v0.5.0-beta.1
  ```

  Restore your dump into an empty database. Then run `docker compose up -d --wait`.

  If a command fails here, fix the cause and go on from that command. Do not start the block again. Your copies in `old` stay as they are.

  Before you update again, choose a new folder for `old`.

### Backup and upgrade reminders

- **Check that your scheduled backups really finish.** Velvet's own backup fails if the server changes anything while it runs, or if the library exceeds the available memory. Stop the web app and server while it runs, then start them again. See [Backups and restore](install.md#backups-and-restore) for larger libraries. From 0.6.0-beta.1 on, once User Data has stored anything, Velvet refuses a backup without `--encrypt`, even if the plugin is disabled. Add it to your backup command and make sure `VELVET_BACKUP_ENCRYPTION_KEY` is set.
- **Moving the bundled database from Alpine to Debian requires an export and restore.** The migration steps above cover this. Skip the export and restore if you already use Debian or external PostgreSQL.
- **Upgrading from before 0.6.0?** Sync across devices is encrypted and opt-in. Those betas had no `VELVET_USER_DATA_KEY`. If it is missing, step 6 adds a new one to `.env`. Do not reuse another key, and keep a copy with your other keys. The first start with the key encrypts the stored data, and older versions cannot read it afterward. Without the key, sync stays off for everyone. Keep the original key if you already use encrypted sync. If you add it later, back up again and run `docker compose up -d`; a restart alone does not read `.env` again. After the update:
  1. The administrator opens **Administration → Plugins**, chooses **Review update to 0.12.0**, ticks the storage and approval boxes, and presses **Approve and activate**.
  2. Each person presses **Enable sync** once under **Settings → Privacy**.
- **Collections look empty until sync is back on. Nothing is deleted.** Favorites, lists and history return after both steps. Items saved in a browser while sync was off are not merged. They stay in that browser and show again if sync is turned off. See [Personal sync and recovery](../apps/server/docs/user-data-privacy.md).
- **Be prepared to sign in again** after the update.
- **Update Velvet Server, the web app and all [remote transcode workers](../apps/server/docs/remote-transcoding.md) together.** Set `VELVET_VERSION=v0.7.0-beta.1` on each host and check any image overrides. The server can discover older workers but only schedules jobs on protocol 4. Allow for local encoding during the upgrade. Keep the existing worker keys. If you roll back, roll back the workers as well.
- **If you use nginx, add one line.** Put `large_client_header_buffers 4 32k;` in the `server` block. Without it, scene lists and search fail for anyone who hides more than about 150 items, blocked and watched ones together. The update alone does not change your nginx settings. See the nginx note in [Install Velvet](install.md).
- **Pick a quiet moment.** Update when no scan, backup or other long job is running. Pages may stall while the database updates.

## What changed since 0.6

- **Home** puts scene recommendations and vertical videos ahead of new films. Most shelves reserve their space while loading. The vertical video row can briefly appear and then disappear if the library has no vertical videos.
- **Search** keeps filters within reach. Results usually start appearing after you type two characters. A single Chinese character, Japanese kana or Korean syllable can also start a search.
- **Galleries** open in a responsive mosaic with the newest galleries first. Paging keeps its order when many galleries share a date or blocked items interrupt a page.
- **The floating player** keeps the VR projection when you leave a scene. Its compact menu includes fullscreen, casting and picture in picture where supported. Entering fullscreen keeps keyboard focus in the player.
- **TMDB** can look up people by ID and suggest matches by name. Review suggestions in **Match Review**. If one performer already has several TMDB IDs, approving one for lookups keeps the other links and credits intact. Conflicting provider identities also prevent automatic scene merges.

## Playback and reliability

- The server prepares the User Data plugin at startup when enabled. This can shorten the wait on the first page that uses it.
- The web player can wait for the first HLS playlist on the initial request, including when the server copies the video. It retries on older servers. The player keeps volume, mute and speed settings across source changes.
- VR playback adjusts rendering work when frames drop. Background reads slow down during high-bitrate conversions. A third simultaneous stream copy is [optional](../apps/server/docs/deployment.md#playback-encoder-slots). Keep the default of two unless your storage can sustain three.
- **Concurrent searches could fail when PostgreSQL ran out of shared memory.** Velvet now retries affected catalog searches once without parallel workers. A search limited to scenes uses one process, which can make the first few searches for common words slower. The bundled database has 1 GiB of shared memory. We recommend the same for an [external PostgreSQL container](../apps/server/docs/deployment.md#using-an-external-postgresql).
- A recommendation timeout or temporary image lookup failure now returns a retryable response. An interrupted lookup no longer looks like a missing image or a permissions error.
- Remote transcode workers limit how long they wait for incoming requests and close requests with unused bodies. Thanks to ZenJabba for the follow-up report.
- Personal sync checks consent before reading reset information. The web app recovers unsaved playback positions without replaying stale saves.

## Known limits

- Startup time varies with storage, network conditions, the source video and available encoders. Desktop VR checks do not establish headset performance.
- A slow database can still leave Home recommendations temporarily unavailable. Retry after the server recovers.
- The Android and Apple apps require HTTPS. The optional plain HTTP setup is for browsers on a trusted network.
