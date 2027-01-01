# Performer identity backfill

The performer identity backfill runs the cross-provider performer check once over a library's
existing performers:

- It splits records that hold several StashDB people.
- It merges records the evidence says are one person.
- It lists the rest under **Possible same performers**.

New performers are checked as providers apply them. The backfill is only for the performers a
library already has.

It is a maintenance operation. Core is stopped, and `velvet-performer-identity` runs against the
database. The tool:

- runs a dry run (the apply's steps in one transaction, rolled back);
- then runs the apply in the same window;
- commits each performer the apply walks in its own transaction, with its recorded actions and
  checkpoint;
- stops at the first action that is not the dry run's, with that performer rolled back.

The API's start route refuses with `performer_identity_backfill_maintenance`.

Every split and merge it makes is reversible: an unsplit, or an unmerge. A verified backup is still
the way back from the whole operation.

## What to expect

Measured on a copy of a large library at its current schema, on PostgreSQL 17.11 with ordinary
durability settings (`fsync`, `synchronous_commit` and `full_page_writes` on, `wal_level=replica`,
`max_wal_size=1GB`, 5-minute checkpoints), in a container limited to 4 CPUs and 4 GB:

| Step | Large library (26,368 performers) | Small library (125) |
|---|---|---|
| Migrations to `20261124000500` (once) | 11 s | |
| Dry run | 65 min 12 s, 1.42 GB of WAL | 1.4 s, 0.9 MB |
| Apply | 58 min 40 s, 1.13 GB of WAL | 1.6 s, 1.0 MB |
| What it did | 562 records split into 1,384 new performers, 10 left whole for review, 1,504 merges, 5,029 pairs proposed, 7,105 actions | 1 merge, 2 proposals, 3 actions |

The apply's actions were the dry run's, all 7,105, in order. So were its counts. An apply
killed after 4,800 performers (19 minutes in) resumed and finished in 38 min 6 s, five of those
minutes spent waiting out the killed run's lease. It wrote 0.75 GB of WAL for the rest, and it
ended with every performer, provider ID and scene link the same as the uninterrupted apply's.

Run in the same window, the dry run and the apply take about as long as each other. A dry run
costs no less than its apply: it does the same work, then rolls it back.

Plan a window of three hours:
- about 2 h 5 min for the two runs on comparable hardware;
- the backup and its check before them;
- room for one resume.

On faster storage or more CPU, expect less.

## Disk and WAL headroom

- **WAL.** The two runs write about 2.6 GB of WAL, the dry run included: its writes are logged
  even though it rolls them back.
  - Without WAL archiving or a replication slot, `pg_wal` stays within `max_wal_size` (1 GB in
    the rehearsal), because checkpoints recycle it. In the rehearsal it never grew past that.
  - With archiving or a slot, the whole 2.6 GB stays until it is archived or consumed. Leave that
    much free on the WAL volume, and make sure the archive keeps up.
- **Database.** The database grows by about 160 MB: split and merge events, the runs' actions,
  the proposals, and row versions until autovacuum reclaims them.
- **Backup.** The backup needs its own room. Put it off the database volume if you can.
- **Rule of thumb.** Leave at least 5 GB free on the database volume besides the backup.

Check before starting:

```sh
docker compose exec -T postgres df -h /var/lib/postgresql/data
docker compose exec -T postgres psql -U velvet -d velvet -Atc \
  "SELECT pg_size_pretty(pg_database_size('velvet')), current_setting('max_wal_size'), current_setting('archive_mode')"
```

## Before you start

1. **Take a backup and verify it.** With Core still running or already stopped:

   ```sh
   docker compose exec -T postgres pg_dump -U velvet -d velvet -Fc > velvet-before-identity.dump
   docker compose exec -T postgres pg_restore --list < velvet-before-identity.dump > /dev/null && echo readable
   ```

   Then restore it into a scratch database, and compare a few counts with the live one:

   ```sh
   docker compose exec -T postgres createdb -U velvet velvet_restore_check
   docker compose exec -T postgres pg_restore -U velvet -d velvet_restore_check --no-owner < velvet-before-identity.dump
   for db in velvet velvet_restore_check; do
     docker compose exec -T postgres psql -U velvet -d "$db" -Atc \
       "SELECT count(*) FROM catalog_entities WHERE kind = 'performer'"
   done
   docker compose exec -T postgres dropdb -U velvet velvet_restore_check
   ```

   Keep the dump until the possible-same-performer list has been worked through.

2. **Deploy the release** that carries this backfill, without starting it yet. Its migrations run
   when the tool opens the database, as Core's start would run them.

3. **Stop Core and Web**, and leave PostgreSQL running:

   ```sh
   docker compose stop velvet-web velvet-server
   ```

   Nothing else may be connected to the database. The tool lists any other client and refuses to
   start until it is gone.

   **Core stays stopped from the dry run until the apply has finished**, across any resume. The
   apply repeats the dry run. A resume does not read the library's fingerprint again, because the
   apply's own commits changed it. If Core was started at any point in between, do not resume: run
   a new dry run and apply that.

## Run it

Run the dry run and the apply, every library, in one go:

```sh
docker compose run --rm --no-deps --entrypoint /velvet-performer-identity velvet-server --apply
```

Progress goes to stderr: one line per batch of 100 performers. A JSON report goes to stdout,
covering each library's dry run and apply. Each part gives:

- its job ID and status;
- counts of examined, split, merged and proposed, and skips by reason;
- its recorded actions;
- the seconds it took and the WAL it wrote.

Keep the report.

To read the dry run's actions before applying:

1. Run without `--apply`.
2. Read the actions:

   ```sh
   docker compose exec -T postgres psql -U velvet -d velvet -Atc \
     "SELECT seq, action FROM performer_identity_backfill_actions WHERE job_id = '<dry run job>' ORDER BY seq"
   ```

3. Apply that dry run, library by library, in the same window:

   ```sh
   docker compose run --rm --no-deps --entrypoint /velvet-performer-identity velvet-server \
     --library <library ID> --apply-dry-run <dry run job>
   ```

An apply only goes through if nothing changed since its dry run. Before its first change, it checks
the dry run's fingerprint of the library under the library's identity lock. As it goes, it checks
every action against the dry run's.

## When it stops

Each stop below ends with exit status 1, and the report names the error.

- **Another client connected.**
  - When: before the run, or between batches.
  - What happened: the apply stopped after its last committed performer.
  - Next: disconnect the client, then resume (below).
- **Interrupted.** Ctrl-C, a lost connection or a host restart.
  - What happened: the performer in flight was rolled back, and everything before it is committed
    with its actions.
  - Next: resume:

    ```sh
    docker compose run --rm --no-deps --entrypoint /velvet-performer-identity velvet-server \
      --library <library ID> --resume <apply job>
    ```

    The report prints this command when the apply can be resumed. A resume waits for the
    interrupted run's five-minute lease to end, then continues from the checkpoint. It must
    still match the dry run, action for action.
  - Resume only if Core stayed stopped since the dry run. A resume refuses
    (`performer_identity_core_ran`) when it can tell Core ran:
    - the apply's job was queued again, which only Core's recovery does;
    - a performer, provider ID, identity claim, merge or decision of the library was written after
      the apply's last checkpoint.

    That check is cheap, not complete. If Core ran, start over with a new dry run either way.
  - An interrupted dry run is not resumed: run it again.
- **The apply left its dry run.**
  - Error code: `performer_identity_apply_diverged`.
  - The report names the first action that differs. That performer was rolled back, and what came
    before it matched the dry run.
  - The apply job is failed and cannot be resumed. Run a new dry run, and apply that.
- **The library changed since the dry run.**
  - Error code: `performer_identity_inputs_changed`.
  - Nothing was changed. Run the dry run again.
- **The counts differ** (`performer_identity_counts_differ`). Every action matched, but a skip count
  did not. The apply is complete. Compare the two jobs' results before starting Core.

## Abort

- **Stop it.** Press Ctrl-C, or `docker compose kill` the run container. Whatever committed is
  consistent: whole performers, each with its actions.
- **Undo part of it.** Use the performer pages: unmerge, or "Join again" for a split.
- **Undo all of it.** Restore the backup:

  ```sh
  docker compose stop velvet-web velvet-server
  docker compose exec -T postgres dropdb -U velvet velvet
  docker compose exec -T postgres createdb -U velvet velvet
  docker compose exec -T postgres pg_restore -U velvet -d velvet --no-owner < velvet-before-identity.dump
  docker compose exec -T postgres psql -U velvet -d velvet -v ON_ERROR_STOP=1 -c 'ANALYZE'
  ```

  A dump holds no planner statistics. `ANALYZE` makes them again, so pages are not slow at first.
  Then start the release you were on before, or this one again.

## After it

1. Start Core and Web:

   ```sh
   docker compose start velvet-server velvet-web
   ```

2. Read the runs in Activity, as performer identity backfill jobs.
3. Read their actions with `GET /api/v1/libraries/{libraryId}/performer-identity-backfills/{jobId}/actions`.
4. Work through Administration, then **Possible same performers**. Name-only pairs are listed and
   left as they are until an administrator decides them.

## Repair earlier splits and duplicate credits

The repair rechecks active split participants, same-name double credits, and remaining records
that hold multiple StashDB IDs. It can move a credit between former split participants
when the old record is the only one still linked. It uses the latest stored cast for each
provider and scene.
A non-StashDB ID moves when every scene points to the same StashDB person and at least two
scenes agree. It can also move with one possible destination, at least 10 agreeing scenes,
and at least 85% agreement among scenes that agree or contradict. An unconfirmed scene has
no conflicting StashDB credit. It does not lower the agreement rate and moves with the ID.
A scene that names a different StashDB person keeps that person's credit.

On an individual scene, one matching StashDB credit takes the place of a provider-only
duplicate in the cast. Both records keep their provider IDs and claims. Hand-entered
credits and removals keep their authority. Weaker or ambiguous evidence goes to
**Possible same performers**, where proposals resolved by scene corrections remain in
**Resolved by the scene rule** history. A stale StashDB attachment is detached only when a later
cast replaces it with another held ID and no current StashDB cast in the library credits it. StashDB
redirects and merged IDs keep their upstream identity.

Use an already upgraded database. Stop Core and other database clients for both commands.
The repair uses the same exclusive maintenance session as the backfill. The preview rolls back
all catalog work. It writes the plan as JSON on stdout and the totals and 50 most affected
performers on stderr. The report includes the exact credits and ownership to change, provider
IDs to move or detach, records to retire, and review items. The totals separate majority
re-homes and their scene evidence, scene corrections, resolved proposals, and duplicate
credits the plan leaves in place. Both reports list the name, provider IDs, scene count, and
credited studios for every new record from a `name_only_detach` action; the JSON gives each studio's
network when that is another studio. The totals include IDs
detached, records created, potential later merges avoided by grouping IDs at the same studio,
review suggestions, and full-name IDs skipped. The JSON also lists each proposed pair and its
shared studio networks.

The rule reads each ID's name from its attributed provider claim, then from its cast entries,
then from the catalog record. A one-word stage name is a single whitespace-delimited token after Velvet's name normalization,
with at least one Unicode letter in the name. Initials such as “A.J.”, hyphenated names,
digits alongside letters, and unspaced names in non-Latin scripts qualify. Full names and
tokens containing only digits or symbols stay on the original record, as do IDs connected to
them by shared cast evidence or a provider redirect.

On the same original record, disconnected groups with the same normalized stage name are
combined when every attributed scene points to one common studio network. The network is the
top-level parent of the credited studio, or the studio itself when it has no parent. Groups
with unknown or several networks stay separate. Existing performers with a matching name and
credits at a shared network are offered in **Possible same performers**. Existing separation
decisions suppress the suggestion. The operator can reverse each split individually. Each
suggestion records the split that proposed it. Undoing that split removes its unresolved
suggestions, even after the split-off performer was merged back, and undoing any other split
leaves them in place. A not-same decision stays. A merge that brings two suggestions onto one
pair keeps a single suggestion that records both splits: undoing one split leaves it, and
undoing the last removes it. When a merge brings a suggestion onto a pair that already has
another pending proposal, such as a provider ID move or a corroborated match, that proposal
stays with its evidence and Move ID, and it records the split. While any pending item on a
pair records a split, identity checks do not merge the pair or move its IDs automatically;
an administrator's merge, not-same or Move ID still applies. A scene correction on such a
pair moves the scene's credit and leaves the item pending, because it does not decide whether the
two records are one performer. When a merge keeps a provider ID move, the move names the
surviving record. Move ID works from the library as it is when you press it, not as it was when
the move was proposed, and it only ever moves an ID to the record the card names. If that
record has since been merged into another record, Move ID moves nothing, closes the card,
reports it out of date and checks the records again, so a new card names the surviving record
and you approve that one. Match Review sends the destination and provider IDs the card showed
when you pressed Move ID. If a check has changed the card since the page loaded, Move ID moves
nothing, leaves the card as the check wrote it, checks the records again, and reports it out of
date, so you see the current card before approving it. For each provider ID on the card it finds the record that holds the
ID now and plans the move again with the identity check's own rules: a StashDB ID is never
moved, an ID an administrator already moved is not moved again, the scene evidence must still
name the destination, and a pair marked not the same is refused. A recorded split does not stop
Move ID. Move ID applies what is still valid, as a move you can undo. The card is settled only
when every ID on it moved. An ID that is no longer valid stays on the card, its record is checked
again, and Move ID reports the card out of date after moving the others. If nothing on the card
is still valid, Move ID moves nothing, closes the card, and reports the move out of date. A split
the card recorded stays on its pair as a name-only suggestion, and the records are checked again
so the current proposal appears. Undoing any move Move ID made puts the card back as it was when
you pressed it, unless a later check has already replaced it, and checks the records again.
An undone move is never applied automatically, but it is not dropped: each check proposes it
again on its pair's card, marked as undone before, even when the same check moves another ID of
that pair automatically. The card stays pending, or becomes pending again, until you decide the
undone move: Move ID applies it again, and not-same keeps the pair apart for good. Reopening a
not-same card clears the undo of the moves it lists, so the normal rules decide them again.
Before a move is planned, the moving ID's own provider profile is compared with the profile of
each of its current record's other IDs and of each of the destination's IDs. A name or alias is
never compared. Profile evidence only ever makes a move stricter: it never applies a move the
scenes alone would not.

- Strong agreement is a full birth date within a day, the same IAFD person (an `id=` page, or a
  `perfid=` page whose gender matches or is left out; the query is ignored, and an `id=` page is
  never compared with a `perfid=` page), or the same page of one person on a site Core knows. A
  homepage, a bare host, a studio, distributor, network or list page counts for nothing, and so
  does a StashDB, FansDB or ThePornDB page under `/performers` that is not a performer's ID
  (`/performers/search`). A social account, a ThePornDB page by slug rather than ID, a year-only
  birth date (compared by year), country, height, gender and eye color are listed on the card
  but decide nothing.
- A conflict is a birth date more than a day apart (or another year), or IAFD pages of the same
  form naming different people, from any one ID of a record, even when another of its IDs
  agrees. IAFD giving one `perfid=` person both genders, across the moving ID and the ID it is
  compared with, is a conflict too, even when a page that leaves out its gender matches one of
  them. A link giving both an `id=` and a `perfid=` counts as both pages, and an escaped path
  (`id%3D…`) is read unescaped.
- If the current record agrees strongly and the destination has neither agreement nor a
  conflict (a stub), the ID stays where it is, even when the current record also conflicts on
  another field. The card only explains it, because the provider likely lists the person twice
  and the fix is a merge edit there. Neither Move ID nor not-same is accepted for that ID.
- Any other conflict, on either record, means the move is never applied automatically, and the
  card says why. Move ID stays your choice.

The card lists each compared field.
Any merge or unmerge that changes either record of a pending provider ID move, including a
third record merged into either side, queues an identity check of the record that holds the
moving ID. That check proposes each of the record's moves again and takes the ID off every
card that moves it to any other record. A card keeps its moves of other IDs. For example, when
an unmerge gives the moving ID or its destination's StashDB ID back to the restored record, the
card that still names the survivor loses that ID, and a split it recorded stays on its pair as a
name-only suggestion. A move, automatic or by Move ID, takes the moved IDs off every other card
from a record that no longer holds them. Not-same still dismisses the move. Undoing the split
takes it off
that proposal and leaves the proposal. Unmerging a performer gives it back the suggestions it
had when it was merged, for the splits that are still applied.

Set `LIBRARY_ID` to the library you are repairing.

```sh
velvet-performer-identity --library "$LIBRARY_ID" --repair-preview \
  > performer-identity-repair.json 2> performer-identity-repair.txt
```

Render the preview as a review document, and review that rather than the JSON:

```sh
velvet-performer-identity --repair-summary performer-identity-repair.json \
  --base-url "$VELVET_WEB_URL" > performer-identity-repair.md
```

The summary reads only the file. It opens no database, needs no `VELVET_DATABASE_DSN`, and takes
no flag but `--base-url`. It refuses a file the apply would refuse: one edited since the preview
wrote it, or from another version. The document lists, in this order:

- the library, preview version, digest and inputs fingerprint, and what applying does;
- the totals, in words, leaving out those that are zero;
- each new performer from a one-word name: its name, provider IDs, scene count, credited studios
  (with the network, when that is another studio), and the performer it is split from;
- each review suggestion: the new and the existing performer and their shared networks. Nothing is
  merged; an administrator decides each pair later in **Possible same performers**;
- the other actions by kind (splits, stale-ID detaches, provider-ID moves, credit corrections,
  scene-rule folds and items left for review), the credit changes, the proposals the corrections
  close, and the 50 most affected performers;
- how to apply and how to undo.

`--base-url`, the address of Velvet Web, is optional. With it, existing performers' names link to
their pages. Performers the preview creates are never linked: they exist only once the preview is
applied. Names are data and are escaped, so no name can change the document's layout or add a link
or HTML to it.

Approve the document, then apply the exact JSON it was made from, with Core still stopped.

```sh
velvet-performer-identity --library "$LIBRARY_ID" \
  --apply-repair-preview performer-identity-repair.json > performer-identity-repair-applied.json
```

Apply verifies the preview checksum and the library's input fingerprint before committing
any changes. Each transaction holds the library identity lock and applies up to 100 reviewed
actions. It commits the checkpoint with those actions. If interrupted, rerun the same command
with the same JSON. Changes to the cast observations, credits, studio links or hierarchy,
ownership, IDs, or other identity inputs cause the command to stop. Generate and review another preview after such a
change. The new preview starts from the committed catalog state.

The apply report lists the event IDs. Use the event ID to reverse an individual
provider-ID correction, credit correction, or split with Core stopped.

```sh
velvet-performer-identity --library "$LIBRARY_ID" --undo-repair-event "$EVENT_ID"
```

### Apply the approved actions after the library changed

A large preview can take many minutes, and a review takes far longer. If Core ran in between,
metadata refreshes have usually changed the inputs, and `--apply-repair-preview` refuses the
approved file. Do not take a new preview and hope that it matches. Instead, with Core stopped,
let the tool plan again and apply only what you approved, in one stop:

```sh
velvet-performer-identity --library "$LIBRARY_ID" \
  --apply-approved performer-identity-repair.json \
  --report-dir performer-identity-repair-run-1 --base-url "$VELVET_WEB_URL"
```

Repeat `--apply-approved` to list every preview you approved. An action approved in any of them
counts as approved. `--report-dir` is required, and `--base-url` is optional, as for the summary.
Before it opens the database, the command refuses:

- a preview from another version;
- a preview edited after it was written (its digest does not match);
- a preview of another library;
- a preview with two actions of the same substance;
- a report directory that already holds an earlier run's report, held-back preview or summary;
- a report directory holding another library's progress journal, or a journal that cannot be
  read (see "If a run stops before its report" below).

The run then does the following:

1. It plans the repair again from the current library, as `--repair-preview` does. The planning
   rules are the same. This takes as long as a preview.
2. It compares each fresh action with the approved ones by substance: everything the action
   writes or was planned on that a review sees. It ignores only what every preview generates
   again (claim IDs and the IDs of records a split creates), the times on provider ownership
   rows, and the names of records and studios, which the apply does not write. A provider ID
   compares as its namespace and external ID together, so `stashdb:abc` and `theporndb:abc` are
   different IDs. A credit row compares as its scene, the credited record (for a split, the group
   by its provider IDs), and its position and owning providers before and after. A scene-credit
   suppression compares as its scene, provider, the record whose credit it redirects and the
   record that keeps the credit. Per kind:
   - A re-home, stale credit or scene-rule fold, and each move of a proposed move: source,
     destination, moved provider IDs, stale IDs with the time each was attached and their
     evidence scenes, whether it retires the source, the proposal reason, rule, majority and
     undone marks, every list of evidence scenes (agreeing, disagreeing, retained, folded
     contradictions, contradicting, unconfirmed, and whether a scene competes), the scene-credit
     suppressions it records, the cards it closes and its credit rows. So a re-home that now also
     suppresses a cast's credit on a retained scene, a fold that gained a non-Stash cast, or a
     majority re-home that gained an unconfirmed or contradicting scene is a changed action. Two
     stale credits of one pair on different scenes are different actions.
   - A split, stale-ID detachment, split proposal or one-word detachment: the record; each group's
     name, provider IDs, scenes and whether it keeps the record; whether the plan is ambiguous and
     how many IDs it leaves unmatched; the stale IDs with their attach times and evidence scenes;
     the credit rows, including other providers' links the split moves; the new records' studios
     and networks; and the reviews a one-word detachment suggests. A split proposal also compares
     the StashDB people its Match Review card names, because an ambiguous plan has no groups. A
     preview written before previews recorded those people holds its split proposals back once,
     for one more review.

   A test lists every field of every kind as compared or ignored and fails on a field it does not
   list, so the comparison cannot fall behind what the apply writes.
3. It holds back every fresh action that no approved preview holds. Such an action is new, or it
   changed since review, for example the same pair with other IDs or scenes. It also holds back an
   approved action linked to a held-back action, because the plan made one action on the library as
   the earlier ones left it. Two actions are linked when they share a performer record (source,
   destination, split record, created record, credited record or suggested-review partner), a
   provider ID, a Match Review card, or a scene that a proposed move's evidence names and the other
   action changes a credit on. Links chain into groups, and the selection takes or holds back
   each group whole. Two actions that only change credits of different records on the same scene
   are not linked.
4. It rehearses the remaining actions in a transaction that it rolls back. Like the apply, it
   checks the input fingerprint first, then runs the actions in the batches the apply uses (step
   5). Each action checks
   that the rows it was planned on have not changed. If an action fails its checks, the run holds
   back that action's group and rehearses again. The rehearsal does not cover everything:
   - It skips queueing the identity checks, as a preview does, because a PostgreSQL sequence
     cannot be rolled back.
   - It writes no checkpoints, so it never compares a later batch's fingerprint with the one an
     earlier batch recorded.
   - It does not notice Core connecting during the apply.
   - It does not commit.
5. It applies the actions that pass through the same path as `--apply-repair-preview`: the input
   fingerprint, batches with checkpoints, events and undo. If nothing matches, it applies nothing
   and says so. Each batch commits on its own, and a group's actions are kept in one batch: a
   batch holds whole groups, in the order of each group's first action, up to 100 actions, each
   batch in plan order. A group that does not fit beside the groups before it starts the next
   batch. A group of more than 100 actions gets batches of its own, 100 actions each, in plan
   order. `--apply-repair-preview` still cuts its preview into batches of 100 in file order. If
   a batch fails, the batches before it stay applied. Only actions whose batch committed are
   reported as applied. Every other approved action is held back as `apply_failed`, with the
   error, and the run exits with an error.

   So a group applies whole or not at all when it has at most 100 actions. A larger group can be
   left partly applied when one of its later batches fails. The report marks each applied action
   of such a group with the reason `group_partly_applied` and, in `groupApplyFailed`, the plan
   positions of its actions that were not applied, and the summary calls it out. Review those held-back actions before you apply
   again. The checkpoint is kept under the digest of the applied actions in batch order, so a
   rerun of the same plan resumes at the same batch boundary.

Approved actions that the fresh plan no longer has are reported as dropped. Nothing is done for
them, unless an earlier run's progress journal in the report directory records them (see below).

As it applies, the run appends to a progress journal in the report directory,
`approved-repair-progress.jsonl`. The journal is created new at the start and written to disk
after every line. Each line is one JSON object with a `type` and a `time`:

- `start`: the library, the approved files and their digests.
- `committing`, just before a batch commits, and `committed`, right after: the batch's actions,
  each with its plan position (`index`), kind, label, substance key, approved digest and
  `eventIds`, plus the fresh and applied digests.
- `end`, once the report is written: the run's message and the report's path.

The journal is the record of what committed. The run reads it back before it writes the report
and stops with an error if its applied actions differ from what the journal records as
committed. A `committing` line with no `committed` line after it is a batch whose commit the
journal does not record as finished: the run stopped in between, or the commit failed. The report
lists such actions under `commitUnrecorded` and the summary under "Commit not recorded". They are
held back, but may be in the library: check for their event IDs before you apply them again.

At the end the run writes three more new files to the report directory:

- `approved-repair-report.json` contains the counts (approved, fresh, matched, applied, partly
  applied, already applied by an earlier run, dropped, held back), the fresh plan's digest, and the digest of the applied actions,
  which is what the checkpoint is kept under. For every action it gives the position in the
  plan, the kind, a label and the substance key. Applied actions list their event IDs, and an
  applied action of a group that did not apply whole has the reason `group_partly_applied` and
  its `groupApplyFailed` positions. Held-back actions give the reason:
  `not_approved`, `linked_to_held_back` with the plan positions that caused it, `rehearsal_failed`
  with the failed check, `apply_failed` with the error that stopped the apply before the action's
  batch committed, or `duplicate_in_fresh_plan`. The same report goes to stdout. If a batch's
  commit fails in a way that leaves its outcome unknown, the actions are reported as not applied
  and listed under `commitUnrecorded` with their event IDs. Check the library for those events
  before you apply them again: an apply refuses a changed library anyway.
- `held-back-preview.json` is a valid preview that holds exactly the held-back actions, in plan
  order. Review it with `--repair-summary`. Once anything was applied, `--apply-repair-preview`
  refuses it, because its inputs are those of the plan that run made.
- `approved-repair-summary.md` lists what was applied, dropped and held back, and why, and how to
  undo. It names the progress journal and ends with the review document of the held-back actions.

The report also names the journal (`progressJournal`) and the earlier journals it read
(`earlierJournals`). The logs on stderr are JSON lines. The last line summarizes the run with its
counts and file paths, including `progressJournal`. A run that fails logs its error last, with
`progressJournal` once the journal exists.

To apply held-back actions after review, run the command again with Core stopped. List the
earlier approved previews together with the approved held-back preview, and use a new report
directory. Undo applied actions with `--undo-repair-event`, in the reverse of the order the report
lists them.

#### If a run stops before its report

A run that is killed, or loses its database connection, after a batch committed leaves those
actions in the library and only its progress journal in the report directory. Keep that
directory: its journal is the only record of what committed, with the event IDs that undo it.

Each committed batch changes the library's input fingerprint, so a rerun plans again, gets other
digests, and cannot resume the earlier run's checkpoint. The committed actions are no longer in
the fresh plan. Run again with Core stopped, with the same approved previews and **the same
`--report-dir`**. The rerun:

- reads every progress journal in the directory, in the order they were made, and writes its own
  under the next free number (`approved-repair-progress-2.jsonl`, and so on);
- reports an approved action that the fresh plan no longer has as `already_applied`, under
  `alreadyApplied` in the report and "Applied by an earlier run that stopped" in the summary, with
  the event IDs and journal that record it, when a journal records its batch as committed;
- reports such an action as dropped with the reason `commit_unrecorded`, with its event IDs, when
  a journal records only that its batch was about to commit. Check for those events before
  assuming either way.

The match is by substance key, as for approval. It is only as complete as the journal. A journal
does not record undo: an action undone since the earlier run is still listed as applied by it. A
run that stopped between a batch's commit and the journal line after it leaves a `committing`
line, so that batch is reported as `commit_unrecorded`, never silently dropped.

The rerun refuses the directory, before opening the database, when:

- a journal there is another library's, or a run of other approved previews: rerun with the same
  `--apply-approved` files, or use a new directory and check that journal yourself;
- the journal numbers have a gap (say `-3` without `-2`): restore the missing journal, since the
  later ones cannot name everything committed without it;
- a report file is there and a journal has no end line: the stopped run was writing its report.
  The report files are written under a temporary name and linked into place only once synced, so
  a report under its real name is complete, but the journal is still the record. Check it, move
  the report files (not the journals) aside, and rerun in the same directory.

It reads the journals again once its own exists, so a second run started at the same time still
sees what the first committed.

If you rerun with a different report directory, the rerun cannot see the earlier journal. Its
"dropped" list may then include actions the stopped run committed. Check the earlier directory's
journal before you treat a dropped action as never applied.

Corrections created by the queued check are recorded in `performer_identity_corrections`.
A correction that retired an empty source also appears in the destination's merge history
and the normal unmerge restores the source and its corrected credits. Reverse newer changes
to those credits first if they conflict with the snapshot. The performer's **Join again**
action can also reverse a split. To undo a detachment that created several records, reverse
each of its split events.

On a 26,000-performer fixture, preview and apply took about a minute. Longer cast histories
or slower storage can take longer.

Velvet disables PostgreSQL JIT on each connection and in its shipped PostgreSQL services.
After upgrading, an installation that previously disabled JIT with `ALTER SYSTEM SET jit = off`
can restore its database default with `ALTER SYSTEM RESET jit; SELECT pg_reload_conf();`.
