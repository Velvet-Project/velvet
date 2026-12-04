// @vitest-environment node
import { afterEach, describe, expect, it } from 'vitest';

import { createHeadsetFixture, startHeadsetApiServer } from './headset-routes.fixture.js';

const LIMITS = {
  maxWidth: 8192,
  maxHeight: 8192,
  videoCodecs: ['h264', 'hevc', 'vp9', 'av1'],
  maxHevcLevel: 61,
};

describe('/api/headset/v1 session journey', () => {
  let api;
  afterEach(async () => {
    await api?.close();
    api = null;
  });

  it('walks sign-in, home, a list, a scene, playback, events, history and sign-out', async () => {
    const fixture = createHeadsetFixture({ mediaBytes: true });
    api = await startHeadsetApiServer(fixture);
    const cookie = await api.login({ id: 'user-1', name: 'Viewer' });
    const call = async (method, path, body) => {
      const response = await fetch(`${api.origin}/api/headset/v1${path}`, {
        method,
        headers: {
          Cookie: cookie,
          ...(body === undefined ? {} : { 'Content-Type': 'application/json' }),
        },
        ...(body === undefined ? {} : { body: JSON.stringify(body) }),
      });
      const text = await response.text();
      return { status: response.status, body: text ? JSON.parse(text) : null };
    };

    const session = await call('GET', '/session');
    expect(session.status).toBe(200);
    expect(session.body).toMatchObject({
      apiVersion: 'v1',
      user: { name: 'Viewer' },
      personalization: true,
      expiresAt: null,
    });

    const home = await call('GET', '/home');
    expect(home.status).toBe(200);
    expect(home.body.catalog.length).toBeGreaterThan(0);

    const fresh = await call('GET', '/lists/new');
    expect(fresh.status).toBe(200);
    expect(fresh.body).toMatchObject({ key: 'new', pageSize: 24 });
    const card = fresh.body.items.find((item) => !item.problem);
    expect(card).toBeTruthy();

    // The fixture's fixed scenes carry media; the card's own id is a list item.
    const sceneId = '22222222-2222-4222-8222-222222222222';
    const panel = await call('GET', `/scenes/${sceneId}`);
    expect(panel.body).toMatchObject({ playable: true, reason: null });

    const play = await call('POST', `/scenes/${sceneId}/play`, { limits: LIMITS });
    expect(play.status).toBe(200);
    expect(play.body.sources.every((source) => source.url.startsWith('/deovr/m/'))).toBe(true);
    const original = play.body.sources.find((source) => source.kind === 'original');
    const mediaUrl = `${api.origin}${original.url}`;
    const media = await fetch(mediaUrl, { headers: { Range: 'bytes=0-1' } });
    expect(media.status).toBe(206);

    const eventsPath = play.body.events.slice('/api/headset/v1'.length);
    for (const [type, positionMs] of [
      ['start', 0],
      ['progress', 12_000],
      ['end', 20_000],
    ]) {
      expect((await call('POST', eventsPath, { type, positionMs })).status).toBe(204);
    }

    const history = await call('GET', '/lists/history');
    expect(history.status).toBe(200);
    expect(history.body.items.map((item) => item.id)).toContain(sceneId);

    const out = await fetch(`${api.origin}/test/logout`, {
      method: 'POST',
      headers: { Cookie: cookie },
    });
    expect(out.status).toBe(204);
    expect(await call('GET', '/session')).toMatchObject({
      status: 401,
      body: { error: 'signed_out' },
    });
    expect((await fetch(mediaUrl, { headers: { Range: 'bytes=0-1' } })).status).toBe(404);
  });
});
