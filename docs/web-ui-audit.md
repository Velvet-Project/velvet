# Web UI consistency audit · 12 December 2026

Reviewed the deployed web build `88d8a035` on rs90. The check used CSS viewports of 1440 × 900, 820 × 1180 and 390 × 844, plus the original 729 × 1162 Home view. Measurements reflect the default wide layout, medium thumbnails, and the items available during the visit. The checks used a browser with a signed-in session. Physical touch, assistive technology, playback and changes to saved data were outside this pass.

## Home

The sampled wide film, scene and resume cards had matching outer dimensions at each width. The differences are inside the cards and in how sections fill and move. Keep the current width calculation.

| View | Card width × height, rounded | Recently added films | Scene discovery |
| --- | --- | --- | --- |
| Desktop | 292 × 261 | 8 in two rows | 4 columns, wrapping |
| Tablet | 247 × 236 | 8 in three rows, last row has 2 | 3 columns, wrapping |
| Phone | 173 × 194 | 6 in one sideways row, 2 visible | 2 columns, wrapping |
| Original window | 333 × 284 | 6 in one sideways row, 2 visible | 2 columns, wrapping |

### Fix first

- [ ] **H1 · Make discovery navigation predictable.** At 390 px the film strip is 1,098 px wide inside 358 px. Two whole cards fit, hiding any cue to the next four. Continue watching has scroll controls, the film strip has none, and scene discovery scrolls vertically. Use a two-column, three-row grid for the six phone films. Reserve horizontal scrolling for resume. On tablets fill two rows of three before View all. Keep the explicit poster option. Verify at 390, 729, 767, 768 and 820 px. See `FilmRails.tsx`, `HomepageScrollRail.tsx` and `homepageRail.ts`.
- [ ] **H2 · Remove competing swipe targets.** Every sampled recent film on the phone had a horizontally overflowing cast line with a hidden scrollbar inside a horizontally scrolling section. The same problem affected all 12 related film cards. Show complete linked names that fit and a visible +N control to reach the rest. Verify keyboard access and that using a credit never opens the film. See `CanonicalSceneCard.tsx`.
- [ ] **H3 · Keep the headings truthful.** The original Home view repeated the same studio heading and You Might Like twice. One studio section showed five distinct studio link values in 12 cards. Only six matched the first card. IDs did not repeat in the measured feeds. `markFeedSections` assigns a heading from the first reason and permits unrelated cards until a minimum size is reached. Use a neutral heading for mixed groups. Test an alternating feed and a second page without moving previously visible cards.
- [ ] **H4 · Avoid a single recommendation taking a whole row.** Films for you sometimes showed one card followed by blank space. Fold sparse picks into You Might Like with a Film label, preserving ranking, exclusions, feedback, and resume deduplication. Leave Recently added films chronological. Test zero, one, and enough picks for a full row, including a film-only library. See `selectFilmRails` and `homepageVisibleFeed`.

### Follow-up

- [ ] **H5 · Give film picks the same explanation as scene picks.** The sampled Films for you card lacked a Why action. All 12 scene picks in the comparison section had one. `HomepageFeed` passes the reason and vote, while `filmRail` passes only a callback. Surface the actual reason and existing vote when available. Never invent a reason for recent additions.
- [ ] **H6 · Align artwork and preview behavior.** A 505 × 720 poster was contained inside a wide frame, while a 160 × 86 backup filled the adjacent frame. Check authorized backdrop and still availability before attributing this to layout. Keep manual framing and full poster fallback. Match hover transitions on wide imagery and avoid stretching previews. See `WideFilmArtwork.tsx` and `CanonicalSceneCard.tsx`.
- [ ] **H7 · Standardize section actions.** Film rows use View all films without a chevron. Continue watching and performers use View All with a chevron. Use one visible label and icon, retain section-specific accessible names, and preserve library scope.

- [ ] **H8 · Simplify resume actions on narrow cards.** At 390 px a resume card exposed Save or Remove, More and Actions as three separate 44 px controls. On one film the studio link had 23 px for 102 px of text. Keep Save visible, put resume-specific actions in the existing More menu, and keep the Film badge clear of the credits. Verify the menu still supports removing an item from Continue watching and restores focus.

## Catalog, profiles and details

| Surface | Desktop film / scene | Tablet film / scene | Phone film / scene |
| --- | --- | --- | --- |
| Catalog | 295 × 263 / 234 × 252 | 249 × 237 / 249 × 261 | 173 × 194 / 173 × 218 |
| Related titles | 324 × 279 / 324 × 303 | 378 × 310 / 378 × 334 | 173 × 194 / 173 × 218 |

- [ ] **C1 · High priority. Align wide catalog density.** Starting at 1280 px, wide films stay at four columns and scenes switch to five. Use the same column policy for wide cards on the catalog and entity tabs. Update both `sceneGridLayout.ts` and `virtualSceneGridLayout.ts`. Verify the virtualized row count, loading skeleton, return position and last page at 1279 and 1280 px. Keep poster density independent.
- [ ] **C2 · High priority. Unify captions.** The same-width cards above differ in height by 24 px. Film cards opt into compact captions while scene cards use the expanded caption with a different information order. Use title, year and linked studio, then cast for both. Keep feedback and playback controls available. Check long titles, missing year, no cast and mixed recommendations. Consider `CanonicalScenes.tsx`, `RelatedSceneRecommendations.tsx` and `PerformerRecommendations.tsx` together.
- [ ] **C3 · Correct film detail accessibility.** Film and scene articles both announced Scene details on all three viewports. Use the resolved content type in `sceneDetailSections.tsx`. Verify the accessible name on direct links and after navigation between types.

## Navigation and administration

- [ ] **N1 · High priority investigation. Stabilize personal navigation.** Collection and Lists each returned an unavailable message on one direct load and real content on another in the same session. The phone navigation sometimes swapped Collection for Performers. New releases also displayed an alert on one visit and the unavailable state on another. These observations do not establish data loss or a server outage. Trace the capability, activation and recommendation settings checks in `useUserDataCollections`, `CollectionsProvider` and `CollectionAccess`. Distinguish checking, unavailable and retryable failure. Recheck cold and warm loads with each capability state before changing the fallback.
- [ ] **A1 · Improve narrow admin tables.** In Activity, an inner region was 1,110 px wide in 998, 770 and 356 px containers. Phone Performance tables measured 519 and 474 px and Problem reports measured 640 px inside 356 px. Keep primary fields and actions visible, move secondary fields into details, and indicate any remaining horizontal scroll. The page itself stayed within the viewport.

## Coverage and limits

The pass included Home, Scenes, Films, a performer, a studio, film and scene details, Galleries, Performers, Studios, Categories, Collection, Lists, New releases, the Search overlay, Settings and Administration. Admin spot checks covered Metadata providers, Plugins, Activity, Performance and Problem reports. No page-wide horizontal overflow appeared at the sampled widths. The search check covered opening and resizing the overlay, not submitting a query. The sampled profile tabs showed scenes. The film tab recommendation also relies on the shared grid code. No production setting, favorite, history entry or metadata record was intentionally edited.

Retest with the same account, layout preference and thumbnail size. Allow personalized sections to load, then check again after refresh and after returning from details. Include a narrow phone, both sides of the 768 px layout switch, a portrait tablet and both sides of the 1280 px catalog switch. Keep this checklist open until the behavior has been verified.
