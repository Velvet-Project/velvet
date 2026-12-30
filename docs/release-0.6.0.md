# Velvet 0.6.0-beta.1 release notes

This beta updates Velvet Server, the web app and remote transcode workers. Native apps ship separately.

Remote workers now authenticate each job before reading its body and verify the content before processing it. Thanks to ZenJabba for reporting this privately.

## Before you update

Read this part first if you already run a Velvet beta. New installations can go straight to [Install Velvet](install.md).

- **There is no way back without a copy.** An older server does not start on the updated database. Before you change the checkout or `VELVET_VERSION`, choose your case. All three use the steps in [Bundled PostgreSQL upgrade from Alpine to Debian](install.md#bundled-postgresql-upgrade-from-alpine-to-debian), which include the update itself. The copies you make after stopping Velvet are your way back. Velvet's own backup is an extra for small libraries: skip it if you have more than about 5,000 scenes, a large number of images, or less than 6 GB of free memory.
  - **Bundled database on Alpine:** follow all the steps, starting with the two folders.
  - **Bundled database, already on Debian:** set the two folders, then follow steps 1 to 3. Then run this. If you see `Database copied`, go on with steps 6 and 8:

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
  old="/srv/velvet/before-0.6"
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

  With an external database, run this instead:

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
- **Check that your scheduled backups really finish.** Velvet's own backup fails if the server changes anything while it runs, or if the library is too large for the memory. Stop the web app and server while it runs, then start them again. See [Backups and restore](install.md#backups-and-restore) for larger libraries. From 0.6.0-beta.1 on, once User Data has stored anything, Velvet refuses a backup without `--encrypt`, even if the plugin is disabled. Add it to your backup command and make sure `VELVET_BACKUP_ENCRYPTION_KEY` is set.
- **The bundled database moves from Alpine to Debian.** Installations that use the bundled PostgreSQL must export and restore it before switching images. The steps above do that. External databases skip it.
- **Sync across devices is now encrypted and opt-in.** Earlier betas had no `VELVET_USER_DATA_KEY`. Step 6 adds a new one to `.env`. Do not reuse another key, and keep a copy with your other keys. The first start with the key encrypts the stored data, and older versions cannot read it afterward. Without the key, sync stays off for everyone; nothing is lost, and setting it later brings the data back. If you add it later, back up again and run `docker compose up -d`; a restart alone does not read `.env` again. After the update:
  1. The administrator opens **Administration → Plugins**, chooses **Review update to 0.12.0**, ticks the storage and approval boxes, and presses **Approve and activate**.
  2. Each person presses **Enable sync** once under **Settings → Privacy**.
- **Collections look empty until sync is back on. Nothing is deleted.** Favorites, lists and history return after both steps. Items saved in a browser while sync was off are not merged. They stay in that browser and show again if sync is turned off. See [Personal sync and recovery](../apps/server/docs/user-data-privacy.md).
- **Everyone signs in again** after the update.
- **Update Velvet Server, the web app and all [remote transcode workers](../apps/server/docs/remote-transcoding.md) together.** Set `VELVET_VERSION=v0.6.0-beta.1` on each host and check any image overrides. The server can discover older workers but only schedules jobs on protocol 4. Allow for local encoding during the upgrade. Keep the existing worker keys. If you roll back, roll back the workers as well.
- **If you use nginx, add one line.** Put `large_client_header_buffers 4 32k;` in the `server` block. Without it, scene lists and search fail for anyone who hides more than about 150 items, blocked and watched ones together. The update alone does not change your nginx settings. See the nginx note in [Install Velvet](install.md).
- **Pick a quiet moment.** Update when no scan, backup or other long job is running. Pages may stall while the database updates.

For updates after 0.6.0-beta.1, see [Later updates](install.md#later-updates).

## New

- **Use Velvet without HTTPS on your own network.** Opt in with `compose.lan.yaml` and one address you choose. Nothing is encrypted, so use it only on a network you trust. Some browser features and the Android and Apple apps still need HTTPS. See [Plain HTTP on your own network](install.md#plain-http-on-your-own-network).
- Newly found videos appear while a scan is still running. Press Play to move one to the front of the line.
- The server can use an existing PostgreSQL database.
- Optional: HTTP/3 through your reverse proxy, and subtitles made on request with a speech service you run.
- HereSphere: easier device pairing, faster scene lists and synced ratings.
- **Hide watched scenes now covers everything you really watched.** Your 100 most recently watched scenes stay hidden as before. A scene stays hidden for good after a minute of watching, or after a quarter of it if it is shorter than 4 minutes, but never after less than 5 seconds. This applies to Scenes, clips and Verticals on Home. Scenes you watched before the update count only if they are still in your history with at least a minute of watching. It needs User Data 0.12.0, account sync and Personalization.
- **Mark as unwatched** on a card or a scene's page brings a scene back. It also removes the scene from your viewing history.
- **Related scenes now favor scenes with the same performers, studio and tags** instead of mostly the newest ones. Nearly every such list changes.
- Hundreds of texts that were still in English are now translated in all ten other menu languages, including sign-in, privacy and plugin warnings. The translations are AI-written and were not checked by native speakers, so corrections are welcome.

## Faster

- **Search no longer waits for every cover in large libraries.** A cover, date, preview or scene count that is not there within five seconds is left out. Search, the Scenes page and scene details also need fewer reads from the disk. You notice it most when the database does not fit into the server's memory.
- **Related scenes and the suggestions on performer pages need far fewer reads from the disk in large libraries.** Before, they could fail while the database was not in memory yet, as after a start.
- **With a large library, the server can be reached much sooner after a restart,** above all when the database is not in memory yet. Previews and other waiting work go on in the background while you already use Velvet. The first start after this update can still take longer, because it changes the database.
- Prepared videos start sooner, and long ones gain the most. Videos longer than about five and a half hours now play.
- **Videos that are converted while you watch can start sooner,** in browsers other than Safari. The player uses the first pieces the page has already loaded. In the VR view, the first picture appears as soon as it is ready. If your library is on CephFS, mounted on Linux, the server also reads further ahead in large files. How much you notice depends on your server and network.
- **On a connection a little too slow for the quality, a converted video starts sooner in Safari.** In our test with a VR scene it took about 20 seconds instead of about a minute. The quality is lower at first.
- Scene and film cards open without a page transition.
- Several people can start videos with less waiting when the server is converting.
- Filtering by length and sorting by duration are much faster in large libraries. So are pages for popular tags, performers and studios.
- Long lists keep loading as you scroll, with fewer pauses.
- The native apps download much smaller lists, which helps on slow connections.
- The server slows its background work while someone is watching.
- Pressing play no longer waits while old prepared videos are deleted.
- Searching everything at once is much faster in libraries with many images. The first start after the update builds new search indexes in the background.
- Search stays quick while a large import or edit is still being processed. New or changed text can take a little longer to show up in results.

## Fixed

- Signing out works again in every browser and no longer ends in a 403 error.
- The web app loads at `http://127.0.0.1:13000` in Safari's engine instead of showing a blank page.
- Saving a client policy no longer breaks images and downloads.
- Fast seeking no longer ends your playback session.
- **Older video formats now play in Chrome, Edge and similar browsers.** MPEG-2, DivX, Xvid, WMV and VP8 videos are converted while you watch instead of failing.
- When a browser cannot play a video, Velvet tries a few times, then asks for a converted version, and shows **Retry** if that fails too. Before, it could keep trying without end. Your saved place is kept.
- Jumping around quickly in a video no longer stops playback for good.
- Settings and sync no longer fail in Safari before 17.4 and other older browsers because a browser function is missing there. In some of those browsers, videos did not start either. We tested this with the function switched off, not in those browsers.
- **Videos no longer freeze in Safari the first time you open them.** Some stopped after a minute or two and ignored the time bar. Velvet now notices this and loads the video again at the same place, so you may see one short pause.
- **A video that is converted while you watch no longer stops for good in Safari when your connection gets too slow for the quality.** Velvet lowers the quality, and the video plays on at the same place after a pause. In our tests the pause was between 9 and 29 seconds. "Buffering…" and **Retry** now appear while it stands still.
- **The VR view no longer stays jerky in Safari** after you resume a scene or its quality changes. The first two to three seconds can still jerk.
- Saved pages stay separate when a different account signs in.
- Search no longer fails while scenes are being deleted.
- **A failed search now has a "Try again" button.** That includes a search that takes too long. Before, pressing Enter with the same words did nothing.
- A search index can no longer fail to build because of the server's own background work. In large libraries that left title search slow until the next restart.
- An edit or resume position that is cut off by a dropped connection is no longer saved as empty.
- Scenes no longer fails once you block more than 50 performers, studios or tags. The first 50 of each apply on Scenes, Images, Galleries, Performers, Studios, Categories and in search, and Velvet tells you when a list is full.
- **Your block list now hides images and galleries too.** That covers their pages, search, and the galleries of a performer, studio or tag. A block also stays in place when the item is merged into another one.
- Scenes and other scene lists load much faster when you block a lot. With a full block list and 200,000 scenes, the list by date takes about 0.04 seconds instead of 1.7.
- **Blocks now apply to performers, studios and tags too.** Blocked ones disappear from their lists, from Home's performer row, from the featured categories and from discreet mode. Blocked scenes and films disappear from performer and studio pages, and blocked sub-studios from a studio's page.
- The page of a performer or studio you blocked still opens. It now says that you blocked it, with a link to unblock it in Settings.
- Labels in discreet mode are now sorted by name.
- If you turn on slow-query logging in the bundled PostgreSQL, it no longer records what people searched for, blocked or watched. With your own PostgreSQL, set `log_parameter_max_length = 0` to get the same. See [Deployment](../apps/server/docs/deployment.md).
- **What you watch with Personalization off now stays unrecorded.** If it was off at any moment of a scene, nothing more of that scene is saved until you open it again, even if you turn it back on, and the browser stores no position. This also applies in HereSphere and the VR Hub.
- If the server is too busy for a moment to say whether Personalization is on, an open scene asks again by itself and then saves your history and your place. Before, that could take a reload.
- Favorites, history and other personal features come back by themselves after a plugin update on a slow server. Before, they could stay broken.
- A plugin task that was waiting while the plugins that come with Velvet were updated now runs once, with the new version. Before, it could show as "running" for up to five minutes.
- With **Hide watched scenes** on, a vertical clip no longer closes by itself while you watch it.
- Settings now says that watched scenes are not hidden while Personalization is off, which is how new accounts start. The VR Hub's Home follows the same rule.
- A–B loops and saved clips return to their own start and keep repeating, also at the very end of a scene during Play All.
- Settings no longer reloads, losing what you typed, when a background request fails.
- Closing or reloading the page in Chrome, Edge and similar browsers keeps your place to the second, and your watched time.
- Closing a tab you paused earlier no longer replaces a newer position from another device.
- On Scenes and on the performer, studio and tag lists, **Try Again** always unlocks once the wait after "Too many requests" is over.
- The floating player keeps playing as you move around the app, and its controls no longer overlap.
- When saving, removing, reordering or deleting in a list fails, the list stays on screen with a clear message instead of being replaced by the error.
- Vertical videos keep their shape in thumbnails and previews.
- The Watchlist is found again after you change the menu language, instead of being offered a second time.
- The approval page for browser apps, such as the VR Hub, now says what they can do: they work with the account of the person who opens them, including administration if that person is an administrator.
- Scans skip empty files and list them as a warning.
- Velvet asks browsers to use HTTPS for its own host name only, not for names below it. A browser that stored the old rule keeps it until its next HTTPS visit to Velvet.

## Known limits

- The Android and Apple apps need an HTTPS server address.
- DivX, Xvid, ProRes, DV and H.263 videos are always converted for browsers, even where the browser could play them.
- In Safari, one damaged file can make Velvet convert similar videos for that device for up to 30 days.
- In Safari, the subtitle menu can show an empty entry as chosen, and the button can show "on", after the short pause of the freeze fix or when the quality changes. What you see stays right for subtitles from a separate file: the ones you chose go on, and after **Off** they stay away. Choosing again corrects the menu.
- The Safari freeze fix was tested on a Mac only. On iPhone and iPad it is untested, and other browsers there, such as Chrome, do not get it yet. It also does not help while you play over AirPlay, or with the **Browser player** in Settings → Playback.
- The new VR start was tested in a desktop browser, not in a headset.
- The Safari changes for slow connections and for the VR view were tested in a desktop browser with Safari's engine, not in Safari itself or on an iPhone, iPad or headset.
- After Velvet has lowered the quality, it takes at least 10 minutes of smooth play until it goes up again, and longer after a very slow connection.
- If the server is late instead of your connection, the quality can still go down once.
- In Safari, the quality is not lowered while the page is hidden or the video plays on another device. The **Browser player** lowers it, but does not show "Buffering…".
- On a connection that is just barely fast enough, or just barely too slow, a converted video can still take up to about half a minute to start in Safari.
- In Safari, subtitles that are part of the video can come back when the quality changes, even if you switched them off.
- On a very slow disk, the first visit to a scene or performer page can still show a shorter list or **Try again**, and search can leave out covers.
- After a restart with a large library on a slow disk, it can take minutes until previews and other background work are going again in full.
- Velvet's own backup (`backup create`) is only for small libraries. In our tests with generated libraries it needed about 1 GB of memory for every 1,000 to 2,500 scenes, and it fails while the server is changing data. For larger ones, copy the data as in [Backups and restore](install.md#backups-and-restore).
- In very long playlists, some scenes can show as "Unavailable scene".
- If a save fails, your other devices show the older position until you open the scene again in the same browser.
- Your block list only changes what you see. It is not an access rule, and anyone who is signed in can still open an image file by its address. A performer without a portrait can still be shown with a picture from a hidden gallery. The Android and Apple apps do not hide blocked images and galleries yet.
- To edit an image or gallery you blocked, unblock it first.
- Some pages, mostly in Administration, still show some texts in English in every language.
- The Android and Apple apps only recognize a Watchlist that is named "Watchlist". They can offer to create a second one if yours was created on the web in another language.
- Blocks do not apply yet to the performer, studio and tag lists on headset pages, the filter pickers on Scenes, the link to a blocked parent studio, or these lists in the Android and Apple apps. The scene count on a card still includes blocked scenes.
- Right after a very large first import, image pages can take several seconds until the database has gathered its statistics, and longer if you block something.
- In HereSphere and the VR Hub, turn Personalization off before you start a scene. Turning it off and on again while it plays may not be noticed.
- If you change Personalization while the server is not answering, check the switch again later. The change may be stored only in this browser.
- On a very slow server, installing a plugin can fail the first time. Try again after a minute.
- **Hide watched scenes** does not apply to search or to the pages of performers and studios.
- While sync is off, **Hide watched scenes** covers only your 50 most recently watched scenes.
- The Android app, HereSphere and the VR Hub do not report watched time yet, so a scene watched there is hidden only while it is among your 100 most recent.
