// @vitest-environment node
import { describe, expect, it } from 'vitest';

import {
  HEADSET_EVENT,
  HEADSET_PLAY_SAVE_INTERVAL_MS,
  HEADSET_RESUME_MIN_MS,
  HEADSET_WRITE_GAP_MS,
  createPlaybackEventPlanner,
  readPlaybackEvent,
} from './headset-playback-events.js';

const planner = () => {
  let at = 0;
  const events = createPlaybackEventPlanner({ now: () => at });
  return {
    plan: (key, event, timeMs, durationMs = 60_000) =>
      events.plan(key, { event, timeMs }, durationMs),
    advance: (ms) => {
      at += ms;
    },
  };
};

describe('readPlaybackEvent', () => {
  it('reads the event and a time in milliseconds, and nothing else', () => {
    expect(
      readPlaybackEvent({ username: 'viewer', id: 'x', event: 2, time: 1234.6, speed: 1 })
    ).toEqual({ event: 2, timeMs: 1235 });
    // A code newer builds add (buffering, for example) is read, not refused.
    expect(readPlaybackEvent({ event: 7, time: 1000 })).toEqual({ event: 7, timeMs: 1000 });
    for (const body of [
      null,
      {},
      { event: 1.5, time: 0 },
      { event: '1', time: 0 },
      { event: 1, time: -1 },
      { event: 1, time: '5' },
      { event: 1, time: Infinity },
    ]) {
      expect(readPlaybackEvent(body)).toBeNull();
    }
  });
});

describe('createPlaybackEventPlanner', () => {
  it('plans nothing for an unknown event code', () => {
    const { plan, advance } = planner();
    expect(plan('g', 7, 30_000)).toEqual({});
    advance(HEADSET_WRITE_GAP_MS);
    expect(plan('g', -1, 30_000)).toEqual({});
  });

  it('counts one play per grant and updates history on close', () => {
    const { plan, advance } = planner();
    expect(plan('g', HEADSET_EVENT.open, 0)).toEqual({});
    expect(plan('g', HEADSET_EVENT.play, 0)).toEqual({
      history: { plays: 1, watchedSeconds: 0, durationSeconds: 60 },
    });
    advance(HEADSET_WRITE_GAP_MS);
    expect(plan('g', HEADSET_EVENT.close, 30_000)).toEqual({
      history: { plays: 0, watchedSeconds: 30, durationSeconds: 60 },
      resume: { positionMs: 30_000, durationMs: 60_000 },
    });
    advance(HEADSET_WRITE_GAP_MS);
    expect(plan('g', HEADSET_EVENT.close, 30_000)).toEqual({});
    expect(plan('g', HEADSET_EVENT.open, 0)).toEqual({});
    advance(HEADSET_PLAY_SAVE_INTERVAL_MS);
    expect(plan('g', HEADSET_EVENT.play, 12_000)).toEqual({
      resume: { positionMs: 12_000, durationMs: 60_000 },
    });
    expect(plan('other', HEADSET_EVENT.play, 0).history.plays).toBe(1);
  });

  it('saves a pause, a close, and a seek at most every 30 seconds, never under 10 seconds', () => {
    const { plan, advance } = planner();
    plan('g', HEADSET_EVENT.play, 0);
    advance(HEADSET_WRITE_GAP_MS);
    expect(plan('g', HEADSET_EVENT.play, 20_000)).toEqual({
      resume: { positionMs: 20_000, durationMs: 60_000 },
    });
    advance(HEADSET_WRITE_GAP_MS);
    expect(plan('g', HEADSET_EVENT.play, 25_000)).toEqual({});
    expect(plan('g', HEADSET_EVENT.pause, 26_000)).toEqual({
      resume: { positionMs: 26_000, durationMs: 60_000 },
    });
    // Inside the gap: nothing.
    expect(plan('g', HEADSET_EVENT.pause, 27_000)).toEqual({});
    advance(HEADSET_WRITE_GAP_MS);
    expect(plan('g', HEADSET_EVENT.pause, HEADSET_RESUME_MIN_MS - 1)).toEqual({});
    // A close is never held back by the gap; its position is clamped to the length.
    expect(plan('g', HEADSET_EVENT.close, 90_000)).toEqual({
      history: { plays: 0, watchedSeconds: 60, durationSeconds: 60 },
      resume: { positionMs: 60_000, durationMs: 60_000 },
    });
  });

  it('saves no resume point without a known length, and bounds the watched time', () => {
    const { plan, advance } = planner();
    expect(plan('g', HEADSET_EVENT.play, 5e12, 0)).toEqual({
      history: { plays: 1, watchedSeconds: 1_000_000 },
    });
    advance(HEADSET_WRITE_GAP_MS);
    expect(plan('g', HEADSET_EVENT.pause, 30_000, 0)).toEqual({});
  });

  it('keeps a grant unrecorded once personalization was off, and no other grant', async () => {
    const events = createPlaybackEventPlanner({ now: () => 0 });
    const owner = (mode) => async () => ({
      status: 200,
      json: { value: { recommendationMode: mode } },
    });
    const unreadable = () => Promise.reject(new Error('down'));
    const play = (key) => events.plan(key, { event: HEADSET_EVENT.play, timeMs: 0 }, 60_000);
    expect(await events.mayRecord('g', owner('account'))).toBe(true);
    expect(await events.mayRecord('g', unreadable)).toBe(false);
    expect(await events.mayRecord('g', owner('account'))).toBe(true);
    expect(await events.mayRecord('g', owner('off'))).toBe(false);
    expect(await events.mayRecord('g', owner('account'))).toBe(false);
    expect(play('g')).toEqual({});
    expect(await events.mayRecord('other', owner('account'))).toBe(true);
    expect(play('other').history.plays).toBe(1);
  });

  it.each([
    ['never stored', 404, { error: { code: 'settings_not_found' } }, true],
    ['an unknown route', 404, { error: { code: 'not_found' } }, false],
    ['a 404 without a body', 404, null, false],
    ['the plugin missing', 503, { error: { code: 'user_data_unavailable' } }, false],
  ])('takes %s for off, or decides nothing', async (_name, status, json, off) => {
    const events = createPlaybackEventPlanner({ now: () => 0 });
    expect(await events.mayRecord('g', async () => ({ status, json }))).toBe(false);
    const on = async () => ({ status: 200, json: { value: { recommendationMode: 'account' } } });
    expect(await events.mayRecord('g', on)).toBe(!off);
  });

  it('forgets the least recently used grant past its limit', () => {
    const events = createPlaybackEventPlanner({ now: () => 0, maxSessions: 2 });
    const play = (key) => events.plan(key, { event: HEADSET_EVENT.play, timeMs: 0 }, 60_000);
    play('a');
    play('b');
    play('c');
    expect(play('a').history.plays).toBe(1);
    // c is still known: counted, and inside the gap.
    expect(play('c')).toEqual({});
  });
});
