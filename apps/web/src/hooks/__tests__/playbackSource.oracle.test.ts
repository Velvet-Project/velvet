/*
This oracle owns what a page player shows while its playback session is replaced: which plan
`useCanonicalPlaybackSource` returns, and where it places it (`startPosition`), after each
viewer action and each session that becomes ready. It owns
`src/hooks/useCanonicalPlaybackSource.ts#useCanonicalPlaybackSource`.

```ts
source.shiftNetwork('down', 250) // → the current plan plays on until the new one is ready
source.plan // → never a session asked for before the latest one
source.startPosition // → the playhead when the new plan arrives (a seek: its target)
source.shiftNetwork('up', t) // → false after a step-down inside the cooldown
```

Why does a slow session never come back? Every viewer action (another version, a quality step,
a seek outside the stream) asks for a new session, and the answers arrive in any order. Only the
latest ask may replace the plan on screen; an older answer that arrives late is dropped.

The moving parts are the shown plan, the latest ask, the playhead, and the step clock. While an
ask is pending the shown plan keeps playing, so the player never goes blank.

For every sequence of actions and answers, once a plan is shown the hook keeps returning one
(no blank); the plan it returns is the one shown before or the latest ask's, never an earlier
ask's (stale never wins); a newly shown plan is placed at the playhead when it arrived, or at
the seek target for a seek, also when another version was asked for while that seek's session
was pending (playhead kept, within one 2 s segment: exactly here); and after a
step-down that came within STEP_UP_LOCKOUT_MS of a step-up, no step-up is asked for again
until the source changes (cooldown). Source: web playback brief, 2026-12-05.

The model tracks the shown session, the pending asks in order, the playhead and the step clock;
it never reads the hook. The driver mounts the hook with the session module replaced by asks the
history answers in its own order, and observes the plan, the start position and every step
answer after each action.

Limits: failures and retries are not generated (another oracle's ground); a step-down that
reaches the server's floor is not generated (every answer offers less).
*/
import fc from 'fast-check';
import { act, renderHook } from '@testing-library/react';
import { vi } from 'vitest';
import { differs, oracleProperty, pass, type Observation } from '@tanstack/oracles';

import type { PlaybackPlan, PlaybackPlanRequest } from '../../platform/velvet/canonicalScenesSdk';
import { STEP_UP_LOCKOUT_MS } from '../../modules/playback/networkShift';

const asks = vi.hoisted(() => ({
  pending: [] as Array<{ id: number; resolve: () => void; request: PlaybackPlanRequest }>,
  count: 0,
}));

vi.mock('../../platform/velvet/playbackSessions', () => ({
  acquirePlaybackSession: (_scene: string, request: PlaybackPlanRequest) => {
    asks.count += 1;
    const id = asks.count;
    let resolve!: () => void;
    const ready = new Promise<PlaybackPlan>((done) => {
      resolve = () =>
        done({
          sessionId: `s${id}`,
          rendition: { id: request.renditionId ?? 'auto' },
          streamPlan: { video: { action: 'transcode' } },
          masterManifestUrl: `/api/v1/playback-sessions/s${id}/master.m3u8`,
          // Every answer offers less than the last, and more above it.
          networkCap: { bitrate: 10_000_000 - id, canStepUp: true },
        } as unknown as PlaybackPlan);
    });
    asks.pending.push({ id, resolve, request });
    return { ready, release: () => undefined };
  },
  markPlaybackSessionDead: () => undefined,
  warmPlaybackSession: () => undefined,
}));
vi.mock('../../platform/velvet/browserPlayback', () => ({
  prepareBrowserPlaybackRequest: async (
    _edition: string,
    _presentation: string,
    renditionId: string | undefined,
    options: Pick<PlaybackPlanRequest, 'network' | 'startPositionMs'>
  ) => ({ renditionId, network: options.network, startPositionMs: options.startPositionMs }),
}));
vi.mock('../../platform/velvet/playbackProbeSource', () => ({
  resolvePlaybackProbeSource: async () => undefined,
}));

import { useCanonicalPlaybackSource } from '../useCanonicalPlaybackSource';

type Action =
  | { kind: 'play'; toHalves: number }
  | { kind: 'step'; down: boolean; afterSeconds: number }
  | { kind: 'version'; rendition: number }
  | { kind: 'seek'; toHalves: number }
  | { kind: 'answer'; pick: number };

const action: fc.Arbitrary<Action> = fc.oneof(
  fc.record({ kind: fc.constant('play' as const), toHalves: fc.integer({ min: 0, max: 7_200 }) }),
  fc.record({
    kind: fc.constant('step' as const),
    down: fc.boolean(),
    afterSeconds: fc.integer({ min: 0, max: 240 }),
  }),
  fc.record({ kind: fc.constant('version' as const), rendition: fc.integer({ min: 0, max: 2 }) }),
  fc.record({ kind: fc.constant('seek' as const), toHalves: fc.integer({ min: 0, max: 7_200 }) }),
  fc.record({ kind: fc.constant('answer' as const), pick: fc.integer({ min: 0, max: 3 }) })
);

interface History {
  actions: Action[];
}

const history: fc.Arbitrary<History> = fc.record({
  actions: fc.array(action, { minLength: 1, maxLength: 12 }),
});

const START = 10;

interface Step {
  shown: string | null;
  startPosition: number | undefined;
  stepAnswer?: boolean;
}

// The simple story of the promise, never reading the hook.
const model = (h: History): Step[] => {
  let ask = 1;
  let shown = 's1';
  let startPosition: number | undefined = START;
  let playhead = START;
  let clock = 0;
  let rendition = 0;
  // Every ask not yet answered, oldest first; only the latest may be shown.
  const outstanding: Array<{ id: number; place: 'playhead' | number }> = [];
  let latest = 1;
  let lastUpAt: number | undefined;
  let upLocked = false;
  const out: Step[] = [];
  const supersede = (place: 'playhead' | number) => {
    // A seek's target still owed when another version is asked for is that version's place.
    const owed = outstanding.find((pending) => pending.id === latest)?.place;
    ask += 1;
    latest = ask;
    outstanding.push({
      id: ask,
      place: place === 'playhead' && typeof owed === 'number' ? owed : place,
    });
  };
  const waiting = () => outstanding.some((pending) => pending.id === latest);
  for (const a of h.actions) {
    let stepAnswer: boolean | undefined;
    if (a.kind === 'play') playhead = a.toHalves / 2;
    else if (a.kind === 'step') {
      clock += a.afterSeconds * 1000;
      if (waiting()) stepAnswer = false;
      else if (!a.down) {
        stepAnswer = !upLocked;
        if (stepAnswer) {
          lastUpAt = clock;
          supersede('playhead');
        }
      } else {
        if (lastUpAt !== undefined && clock - lastUpAt < STEP_UP_LOCKOUT_MS) upLocked = true;
        stepAnswer = true;
        supersede('playhead');
      }
    } else if (a.kind === 'version') {
      if (a.rendition !== rendition) {
        rendition = a.rendition;
        lastUpAt = undefined;
        upLocked = false;
        supersede('playhead');
      }
    } else if (a.kind === 'seek') {
      supersede(a.toHalves / 2);
    } else if (outstanding.length > 0) {
      // The history picks which ask answers; an earlier ask's answer changes nothing.
      const [answered] = outstanding.splice(a.pick % outstanding.length, 1);
      if (answered.id === latest) {
        shown = `s${answered.id}`;
        startPosition = answered.place === 'playhead' ? playhead : answered.place;
      }
    }
    out.push({ shown, startPosition, ...(stepAnswer === undefined ? {} : { stepAnswer }) });
  }
  return out;
};

const settle = () => act(() => new Promise<void>((done) => setTimeout(done, 0)));

const driver = async (h: History, observe: (checkpoint: string, value: unknown) => void) => {
  asks.pending = [];
  asks.count = 0;
  let playhead = START;
  let now = 0;
  const dateNow = vi.spyOn(Date, 'now').mockImplementation(() => now);
  const { result, rerender, unmount } = renderHook(
    (props: { renditionId: string }) =>
      useCanonicalPlaybackSource({
        sceneId: 'scene',
        presentationId: 'presentation',
        renditionId: props.renditionId,
        startPosition: START,
        currentPosition: () => playhead,
      }),
    { initialProps: { renditionId: 'r0' } }
  );
  try {
    await settle();
    asks.pending.shift()?.resolve();
    await settle();
    for (const [index, a] of h.actions.entries()) {
      let stepAnswer: boolean | undefined;
      if (a.kind === 'play') playhead = a.toHalves / 2;
      else if (a.kind === 'step') {
        now += a.afterSeconds * 1000;
        await act(async () => {
          stepAnswer = result.current.shiftNetwork(a.down ? 'down' : 'up', playhead);
        });
      } else if (a.kind === 'version') rerender({ renditionId: `r${a.rendition}` });
      else if (a.kind === 'seek') await act(async () => result.current.restartAt(a.toHalves / 2));
      else if (asks.pending.length > 0) {
        // Any pending ask, the history's pick: older ones may answer after newer ones.
        const [answered] = asks.pending.splice(a.pick % asks.pending.length, 1);
        await act(async () => answered.resolve());
      }
      await settle();
      observe(`action ${index}`, {
        shown: result.current.plan?.sessionId ?? null,
        startPosition: result.current.startPosition,
        ...(stepAnswer === undefined ? {} : { stepAnswer }),
      });
    }
  } finally {
    unmount();
    dateNow.mockRestore();
  }
};

const steps = (observations: ReadonlyArray<Observation>) =>
  observations.filter((o) => o.checkpoint.startsWith('action ')).map((o) => o.value as Step);

const histories = (id: number) => ({
  arbitrary: history,
  runs: 120,
  fixedSeeds: [20261205 + id],
  fixed: [
    {
      name: 'a slow step answers after a version switch',
      history: {
        actions: [
          { kind: 'play', toHalves: 500 },
          { kind: 'step', down: true, afterSeconds: 1 },
          { kind: 'version', rendition: 1 },
          { kind: 'answer', pick: 0 },
          { kind: 'play', toHalves: 520 },
          { kind: 'answer', pick: 0 },
        ] as Action[],
      },
    },
  ],
});
const AUTHORITY = 'Web playback brief, 2026-12-05 (owner approved).';

const compare =
  (law: string, pick: (step: Step) => unknown) =>
  (_h: History, observations: ReadonlyArray<Observation>, expected: Step[]) => {
    const actual = steps(observations);
    for (const [index, step] of expected.entries()) {
      const seen = actual[index];
      if (!seen || pick(seen) !== pick(step))
        return differs(`action ${index}`, law, seen && pick(seen), pick(step));
    }
    return pass;
  };

oracleProperty({
  id: 'playback.source.no-blank',
  owns: ['src/hooks/useCanonicalPlaybackSource.ts#useCanonicalPlaybackSource'],
  law: {
    statement:
      'For every sequence of actions and answers, once a plan is shown the hook returns a plan after every action.',
    authority: AUTHORITY,
    limits: 'Failures and retries, which may clear the plan, are not generated.',
  },
  histories: histories(1),
  model,
  driver,
  check: compare('no-blank', (step) => step.shown !== null),
});

oracleProperty({
  id: 'playback.source.stale-never-wins',
  owns: ['src/hooks/useCanonicalPlaybackSource.ts#useCanonicalPlaybackSource'],
  law: {
    statement:
      'For every sequence of actions and answers, the plan returned is the one shown before or the latest ask’s, never an earlier ask’s.',
    authority: AUTHORITY,
    limits: 'Failures and retries are not generated.',
  },
  histories: histories(2),
  model,
  driver,
  check: compare('stale-never-wins', (step) => step.shown),
});

oracleProperty({
  id: 'playback.source.playhead-kept',
  owns: ['src/hooks/useCanonicalPlaybackSource.ts#useCanonicalPlaybackSource'],
  law: {
    statement:
      'For every replacement, the new plan is placed at the playhead when it arrived, or at the seek target for a seek, including a version asked for while that seek was pending.',
    authority: AUTHORITY,
    limits: 'The player applies the placement; this oracle checks what the hook asks for.',
  },
  histories: histories(3),
  model,
  driver,
  check: compare('playhead-kept', (step) => step.startPosition),
});

oracleProperty({
  id: 'playback.source.cooldown',
  owns: ['src/hooks/useCanonicalPlaybackSource.ts#useCanonicalPlaybackSource'],
  law: {
    statement:
      'For every history, after a step-down within STEP_UP_LOCKOUT_MS of a step-up, no step-up is asked for until the source changes; no step is asked for while a replacement is pending.',
    authority: AUTHORITY,
    limits: 'A step-down at the server’s floor is not generated.',
  },
  histories: histories(4),
  model,
  driver,
  check: compare('cooldown', (step) => step.stepAnswer),
});
