// @vitest-environment node
import { EventEmitter } from 'node:events';

import { describe, expect, it, vi } from 'vitest';

import { createFirstStreams } from './first-stream.js';

const answer = (status) => new Response(status === 200 ? '#EXTM3U\n' : '{}', { status });
const soon = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
const TIMES = { askMs: 200, totalMs: 300, pauseMs: 5, shareMs: 40 };

// Core's sessions: `answers` is what each question gets in turn, the last one for good.
function setup(answers, options = {}) {
  const started = [];
  const ended = [];
  const asked = [];
  const streams = createFirstStreams({ ...TIMES, ...options });
  const open = (more = {}) =>
    streams.open({
      login: 'ada',
      delivery: ['scene-1', 'rung'],
      start: async () => {
        started.push(`session-${started.length + 1}`);
        return started.at(-1);
      },
      ask: async (sessionId, { wait, signal }) => {
        asked.push({ sessionId, wait });
        const next = answers.length > 1 ? answers.shift() : answers[0];
        return typeof next === 'function' ? next(signal) : answer(next);
      },
      end: async (sessionId) => ended.push(sessionId),
      response: new EventEmitter(),
      ...more,
    });
  return { streams, open, started, ended, asked };
}
// A question Core never answers, until the gateway or the player gives up.
const silent = (signal) =>
  new Promise((_resolve, reject) => {
    signal.addEventListener('abort', () => reject(signal.reason));
  });

describe('the first playlist of a stream', () => {
  it('waits in one session until it is there', async () => {
    const { open, started, asked } = setup([425, 425, 200]);
    const { sessionId, upstream } = await open();
    expect([sessionId, upstream.status]).toEqual(['session-1', 200]);
    expect(started).toHaveLength(1);
    expect(asked).toEqual(Array(3).fill({ sessionId: 'session-1', wait: true }));
  });

  it('gives up after its own limit, and the next request goes on in the same session', async () => {
    const answers = [425];
    const { open, started, ended } = setup(answers, { totalMs: 30 });
    expect((await open()).upstream).toEqual({ preparing: true });
    answers[0] = 200;
    expect((await open()).upstream.status).toBe(200);
    await soon(80);
    expect([started.length, ended]).toEqual([1, []]);
  });

  it('limits each question, also to a Core that says nothing', async () => {
    const { open } = setup([silent], { askMs: 20 });
    expect((await open()).upstream).toEqual({ preparing: true });
  });

  it('shares a session between requests at the same time and right after', async () => {
    const { open, started } = setup([425, 200]);
    const all = await Promise.all([open({ head: true }), open(), open(), open()]);
    all.push(await open());
    expect(all.map(({ sessionId }) => sessionId)).toEqual(Array(5).fill('session-1'));
    expect(started).toHaveLength(1);
  });

  it('never shares between people, sign-ins or deliveries', async () => {
    const { open, started } = setup([200]);
    await open();
    await open({ login: 'ben' });
    await open({ login: 'ada on another device' });
    await open({ delivery: ['scene-1', 'smaller rung'] });
    await open({ delivery: ['scene-2', 'rung'] });
    expect(started).toHaveLength(5);
  });

  it('starts anew once nobody asked for a while', async () => {
    const { open, started, ended } = setup([200]);
    await open();
    await soon(80);
    await open();
    // A played session is never ended here.
    expect([started.length, ended]).toEqual([2, []]);
  });

  it('ends a session only when its player hung up and nobody came back', async () => {
    const answers = [silent];
    const { open, started, ended } = setup(answers);
    const response = new EventEmitter();
    const left = open({ response });
    await soon(10);
    response.emit('close');
    expect((await left).upstream).toBeNull();
    // It comes back in time, and plays: nothing is ended.
    answers[0] = 200;
    expect((await open()).sessionId).toBe('session-1');
    await soon(80);
    expect(ended).toEqual([]);
    // One that never comes back.
    answers[0] = silent;
    const gone = new EventEmitter();
    const never = open({ response: gone });
    await soon(10);
    gone.emit('close');
    await never;
    await soon(80);
    expect([started.length, ended]).toEqual([2, ['session-2']]);
  });

  it('keeps a session while another device still waits for it or plays it', async () => {
    const answers = [silent, silent];
    const { open, ended } = setup(answers, { askMs: 120, totalMs: 120 });
    const response = new EventEmitter();
    const first = open({ response });
    const second = open();
    await soon(10);
    response.emit('close');
    await first;
    await soon(70);
    expect(ended).toEqual([]);
    await second;
    answers.splice(0, 2, 200);
    await open();
    const late = new EventEmitter();
    answers[0] = silent;
    const third = open({ response: late });
    await soon(10);
    late.emit('close');
    await third;
    await soon(80);
    expect(ended).toEqual([]);
  });

  it('ends a session started for a HEAD that no GET followed', async () => {
    const { open, ended } = setup([200]);
    await open({ head: true });
    await soon(80);
    expect(ended).toEqual(['session-1']);
  });

  it.each([403, 409, 500, 503])('passes a %i on, asks no more and forgets it', async (status) => {
    const { open, started, asked, ended } = setup([status]);
    expect((await open()).upstream.status).toBe(status);
    expect([started.length, asked.length]).toEqual([1, 1]);
    await open();
    expect(started).toHaveLength(2);
    await soon(80);
    expect(ended).toEqual([]);
  });

  it('replaces a shared session that has ended since, once', async () => {
    const { open, started } = setup([200, 404, 200]);
    await open();
    expect(await open()).toMatchObject({ sessionId: 'session-2', upstream: { status: 200 } });
    const gone = setup([404]);
    expect((await gone.open()).upstream.status).toBe(404);
    expect([started.length, gone.started.length]).toEqual([2, 1]);
    // Each request replaces one at most, also when the next is gone too.
    const always = setup([200, 404]);
    await always.open();
    await Promise.all([always.open(), always.open()]);
    expect(always.started).toHaveLength(2);
  });

  it('replaces a remembered session that failed since, as after a restart of Core', async () => {
    const { open, started, asked } = setup([200, 409, 200]);
    await open();
    expect(await open()).toMatchObject({ sessionId: 'session-2', upstream: { status: 200 } });
    expect([started.length, asked.length]).toEqual([2, 3]);
  });

  it('replaces it once for two requests that wait at that moment', async () => {
    const dead = new Set();
    const { open, started } = setup([200]);
    await open();
    dead.add('session-1');
    const ask = async (sessionId) => {
      await soon(5);
      return answer(dead.has(sessionId) ? 409 : 200);
    };
    const both = await Promise.all([open({ ask }), open({ ask })]);
    expect(both.map(({ sessionId }) => sessionId)).toEqual(['session-2', 'session-2']);
    expect(both.map(({ upstream }) => upstream.status)).toEqual([200, 200]);
    expect(started).toHaveLength(2);
  });

  it('never repeats a conversion that fails', async () => {
    const failing = async () => {
      await soon(5);
      return answer(409);
    };
    // New, with two requests waiting: both hear of it, nothing starts again.
    const fresh = setup([200]);
    const both = await Promise.all([fresh.open({ ask: failing }), fresh.open({ ask: failing })]);
    expect(both.map(({ upstream }) => upstream.status)).toEqual([409, 409]);
    expect(fresh.started).toHaveLength(1);
    // Remembered: one new session, and its failure is passed on to everybody.
    const known = setup([200]);
    await known.open();
    const all = await Promise.all([known.open({ ask: failing }), known.open({ ask: failing })]);
    expect(all.map(({ upstream }) => upstream.status)).toEqual([409, 409]);
    expect(known.started).toHaveLength(2);
  });

  it('forgets a start that failed', async () => {
    const { open, started } = setup([200]);
    const start = vi.fn(async () => {
      throw new Error('no plan');
    });
    await expect(open({ start })).rejects.toThrow('no plan');
    await open();
    expect(started).toHaveLength(1);
  });

  it('remembers and waits for a limited number only', async () => {
    const few = setup([200], { rememberedMax: 1 });
    await few.open();
    await few.open({ delivery: ['other'] });
    await few.open({ delivery: ['other'] });
    expect(few.started).toHaveLength(3);

    const { open, asked } = setup([silent], {
      waitingMax: 3,
      waitingPerLogin: 2,
      askMs: 30,
      totalMs: 30,
    });
    const each = (login, delivery) => open({ login, delivery: [delivery] });
    await Promise.all([
      each('ada', 1),
      each('ada', 2),
      each('ada', 3),
      each('ben', 1),
      each('eve', 1),
    ]);
    expect(asked.map(({ wait }) => wait)).toEqual([true, true, false, true, false]);
    asked.length = 0;
    await each('ada', 1);
    expect(asked[0].wait).toBe(true);
  });
});
