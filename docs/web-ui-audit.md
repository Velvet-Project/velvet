# Web UI consistency audit · 12 December 2026

Reviewed the deployed web build `88d8a035` on rs90. The check used CSS viewports of 1440 × 900, 820 × 1180 and 390 × 844, plus the original 729 × 1162 Home view. Measurements reflect the default wide layout, medium thumbnails, and the items available during the visit. The checks used a browser with a signed-in session. Physical touch, assistive technology, playback and changes to saved data were outside this pass.

## Local follow-up

Checks below mark implementation. The measurements and examples record the original deployment. A signed-in recheck on the updated deployment is still pending.

- Home discovery now wraps. Home title grids and discovery pages use up to three rows and four columns. The default wide layout fits six titles on phones, nine on tablets and twelve on desktop. Home shows Continue Watching, Recommended Performers, Recommended Films and Recommended Scenes before recent additions and themed discovery. When either title row has no recommendations, it shows New Films or New Scenes instead. Empty sections stay hidden. Titles shown above stay out of the endless feed. Remaining recent films enter the same discovery feed as scenes. The performer row shows watch-based picks from the current directory page and eligible cast, or New Performers when no picks qualify. Rail arrows appear only where scrolling is possible. Playing previews hide Film, resolution, duration and Save. Hovering or focusing Save reveals it. Leaving the scrubber for the artwork requests playback at the selected time without another hover delay. The resume menu, cast disclosure and collection retry have interaction tests.
- Wide catalogs and entity grids use the same column counts and captions. The virtual grid tests include 1279 and 1280 px, the last item and the separate poster preference. Film details have a distinct accessible name outside discreet mode.
- Administration keeps identifying fields and actions visible, with secondary values in Details on narrow screens. Activity also wraps long diagnostics.
- Production CSS checks in headless Chromium used layout fixtures at 320, 390, 729, 767, 768, 820, 1024, 1279, 1280 and 1440 px. A 9:16 scene kept its shape at all ten widths. These checks cover layout geometry. They do not verify playback or the availability of artwork on rs90.
- The production build, bundle budget, React render budget and lint passed. The full suite passed 6,088 tests with two skips. The final artwork and admin adjustments passed a focused 79-test rerun.
- Collection now waits for activation and capability checks and offers retry on a failed lookup. The transient cause in the live session remains unconfirmed.

## Home

The sampled wide film, scene and resume cards had matching outer dimensions at each width. The differences are inside the cards and in how sections fill and move. Keep the current width calculation.

| View | Card width × height, rounded | Recently added films | Scene discovery |
| --- | --- | --- | --- |
| Desktop | 292 × 261 | 8 in two rows | 4 columns, wrapping |
| Tablet | 247 × 236 | 8 in three rows, last row has 2 | 3 columns, wrapping |
| Phone | 173 × 194 | 6 in one sideways row, 2 visible | 2 columns, wrapping |
| Original window | 333 × 284 | 6 in one sideways row, 2 visible | 2 columns, wrapping |

### Fix first

- [x] **H1 · Make discovery navigation predictable.** At 390 px the film strip is 1,098 px wide inside 358 px. Two whole cards fit, hiding any cue to the next four. Continue watching has scroll controls, the film strip has none, and scene discovery scrolls vertically. Use a two-column, three-row grid for the six phone films. Reserve horizontal scrolling for resume. On tablets fill two rows of three before View all. Keep the explicit poster option. Verify at 390, 729, 767, 768 and 820 px. See `FilmRails.tsx`, `HomepageScrollRail.tsx` and `homepageRail.ts`.
- [x] **H2 · Remove competing swipe targets.** Every sampled recent film on the phone had a horizontally overflowing cast line with a hidden scrollbar inside a horizontally scrolling section. The same problem affected all 12 related film cards. Show complete linked names that fit and a visible +N control to reach the rest. Verify keyboard access and that using a credit never opens the film. See `CanonicalSceneCard.tsx`.
- [x] **H3 · Keep the headings truthful.** The original Home view repeated the same studio heading and You Might Like twice. One studio section showed five distinct studio link values in 12 cards. Only six matched the first card. IDs did not repeat in the measured feeds. `markFeedSections` assigns a heading from the first reason and permits unrelated cards until a minimum size is reached. Use a neutral heading for mixed groups. Test an alternating feed and a second page without moving previously visible cards.
- [x] **H4 · Avoid a single recommendation taking a whole row.** Films for you sometimes showed one card followed by blank space. Fold sparse picks into You Might Like with a Film label, preserving ranking, exclusions, feedback, and resume deduplication. Leave Recently added films chronological. Test zero, one, and enough picks for a full row, including a film-only library. See `selectFilmRails` and `homepageVisibleFeed`.

### Follow-up

- [x] **H5 · Give film picks the same explanation as scene picks.** The sampled Films for you card lacked a Why action. All 12 scene picks in the comparison section had one. `HomepageFeed` passes the reason and vote, while `filmRail` passes only a callback. Surface the actual reason and existing vote when available. Never invent a reason for recent additions.
- [x] **H6 · Align artwork and preview behavior.** A 505 × 720 poster was contained inside a wide frame, while a 160 × 86 backup filled the adjacent frame. Check authorized backdrop and still availability before attributing this to layout. Keep manual framing and full poster fallback. Match hover transitions on wide imagery and avoid stretching previews. See `WideFilmArtwork.tsx` and `CanonicalSceneCard.tsx`.
- [x] **H7 · Standardize section actions.** Film rows use View all films without a chevron. Continue watching and performers use View All with a chevron. Use one visible label and icon, retain section-specific accessible names, and preserve library scope.

- [x] **H8 · Simplify resume actions on narrow cards.** At 390 px a resume card exposed Save or Remove, More and Actions as three separate 44 px controls. On one film the studio link had 23 px for 102 px of text. Keep Save visible, put resume-specific actions in the existing More menu, and keep the Film badge clear of the credits. Verify the menu still supports removing an item from Continue watching and restores focus.

## Catalog, profiles and details

| Surface | Desktop film / scene | Tablet film / scene | Phone film / scene |
| --- | --- | --- | --- |
| Catalog | 295 × 263 / 234 × 252 | 249 × 237 / 249 × 261 | 173 × 194 / 173 × 218 |
| Related titles | 324 × 279 / 324 × 303 | 378 × 310 / 378 × 334 | 173 × 194 / 173 × 218 |

- [x] **C1 · High priority. Align wide catalog density.** Starting at 1280 px, wide films stay at four columns and scenes switch to five. Use the same column policy for wide cards on the catalog and entity tabs. Update both `sceneGridLayout.ts` and `virtualSceneGridLayout.ts`. Verify the virtualized row count, loading skeleton, return position and last page at 1279 and 1280 px. Keep poster density independent.
- [x] **C2 · High priority. Unify captions.** The same-width cards above differ in height by 24 px. Film cards opt into compact captions while scene cards use the expanded caption with a different information order. Use title, year and linked studio, then cast for both. Keep feedback and playback controls available. Check long titles, missing year, no cast and mixed recommendations. Consider `CanonicalScenes.tsx`, `RelatedSceneRecommendations.tsx` and `PerformerRecommendations.tsx` together.
- [x] **C3 · Correct film detail accessibility.** Film and scene articles both announced Scene details on all three viewports. Use the resolved content type in `sceneDetailSections.tsx`. Verify the accessible name on direct links and after navigation between types.

## Navigation and administration

- [x] **N1 · High priority investigation. Stabilize personal navigation.** Collection and Lists each returned an unavailable message on one direct load and real content on another in the same session. The phone navigation sometimes swapped Collection for Performers. New releases also displayed an alert on one visit and the unavailable state on another. These observations do not establish data loss or a server outage. Trace the capability, activation and recommendation settings checks in `useUserDataCollections`, `CollectionsProvider` and `CollectionAccess`. Distinguish checking, unavailable and retryable failure. Recheck cold and warm loads with each capability state before changing the fallback.
- [x] **A1 · Improve narrow admin tables.** In Activity, an inner region was 1,110 px wide in 998, 770 and 356 px containers. Phone Performance tables measured 519 and 474 px and Problem reports measured 640 px inside 356 px. Keep primary fields and actions visible, move secondary fields into details, and indicate any remaining horizontal scroll. The page itself stayed within the viewport.

## Coverage and limits

The pass included Home, Scenes, Films, a performer, a studio, film and scene details, Galleries, Performers, Studios, Categories, Collection, Lists, New releases, the Search overlay, Settings and Administration. Admin spot checks covered Metadata providers, Plugins, Activity, Performance and Problem reports. No page-wide horizontal overflow appeared at the sampled widths. The search check covered opening and resizing the overlay, not submitting a query. The sampled profile tabs showed scenes. The film tab recommendation also relies on the shared grid code. No production setting, favorite, history entry or metadata record was intentionally edited.

Retest with the same account, layout preference and thumbnail size. Allow personalized sections to load, then check again after refresh and after returning from details. Include a narrow phone, both sides of the 768 px layout switch, a portrait tablet and both sides of the 1280 px catalog switch. Verify a known portrait scene both from the catalog and through Clips. Check playback controls, switching versions and returning from the mini player.

## Release review · 16 December 2026

The signed-in RS90 review covered Home, Scenes, Films, portrait scene and film details, Performers, Studios, Collection, Settings and Admin at phone, tablet and desktop widths. Galleries, Categories and Search had additional narrow and compact desktop checks. No page-level horizontal overflow was observed on those routes. An internal header collision still occurred even when the page width looked correct.

| Priority | Finding | Resolution |
| --- | --- | --- |
| High | At 1536 CSS pixels the search field covered 80 pixels of My Collection. | Give navigation the space between the brand and search. Keep secondary links in More until the navigation itself has room. |
| High | Home performers could come from the first library even when Home selected Main Library. | Pass the selected library into the directory query and isolate its cached results. |
| Medium | Some cast overflow buttons measured only 13 by 20 CSS pixels. | Reserve at least 24 by 24 for inline counts and use 44 for primary actions and menu rows. Keep the compact card caption at its existing minimum height. |
| Medium | A late favorites response could update a discarded provider. | Invalidate the outstanding read during cleanup. |

### Reference for native clients

Keep title, year, studio and cast in the same reading order. Keep the title action menu beside the caption, with recommendation explanations inside. Preserve access to the full cast even when only the overflow count fits. Use native target sizes, focus behavior and text scaling. On TV, ensure the remote can reach each action and focus returns to the originating card after dismissal. Treat the selected library and content filters as part of every Home row's identity.

### Approved cross-platform behavior

- On film details, show the first four linked performers in credit order. Offer **View full cast** only when more names exist. Keep the full credits and crew section intact. Scene details continue to show all linked performers.
- On desktop, keep My Collection in primary navigation whenever collection access is available. Keep it accessible while searching. Use platform-native placement on touch and TV.
- On mobile cards, keep the compact inline extra-performer count. Opening it shows the full cast and dismissing it restores focus to the count. Preserve the existing card height.

The viewport checks cover layout. They do not establish physical touch accuracy, screen-reader behavior, remote focus or native parity.
