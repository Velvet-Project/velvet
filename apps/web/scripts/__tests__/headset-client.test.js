// @vitest-environment node
import { afterEach, describe, expect, it } from 'vitest';
import {
  createHeadsetFixture,
  startHeadsetServer,
} from '../../src/modules/webxr/server/headset-routes.fixture.js';
import { parseHeadsetArgs, runHeadsetCheck } from '../headset-client.js';

const servers = [];
afterEach(async () => Promise.all(servers.splice(0).map((server) => server.close())));
const start = async (options, serverOptions) => {
  const fixture = createHeadsetFixture({ mediaBytes: true, ...options });
  const server = await startHeadsetServer(fixture, serverOptions);
  servers.push(server);
  return { fixture, origin: server.origin };
};

describe('headset-client heresphere', () => {
  it('signs in, walks the library and scan, opens scenes and probes media', async () => {
    const { fixture, origin } = await start();
    const report = await runHeadsetCheck({
      baseUrl: origin,
      mode: 'heresphere',
      username: 'viewer',
      code: fixture.device.code,
    });
    expect(report.steps.filter((step) => !step.ok)).toEqual([]);
    expect(report.ok).toBe(true);
    expect(report.steps.map((step) => step.name)).toEqual(
      expect.arrayContaining(['auth', 'library', 'scan', 'video', 'media'])
    );
    expect(JSON.stringify(report)).not.toContain(fixture.device.code);
  });

  it('fails at auth with a wrong code and stops', async () => {
    const { origin } = await start();
    const report = await runHeadsetCheck({
      baseUrl: origin,
      mode: 'heresphere',
      username: 'viewer',
      code: 'WRONG-CODE',
    });
    expect(report.ok).toBe(false);
    expect(report.steps.at(-1)).toMatchObject({ name: 'auth', ok: false });
  });
});

describe('headset-client deovr', () => {
  it('signs in with the login form, opens scenes and probes media', async () => {
    const { fixture, origin } = await start();
    const report = await runHeadsetCheck({
      baseUrl: origin,
      mode: 'deovr',
      username: 'viewer',
      code: fixture.device.code,
    });
    expect(report.steps.filter((step) => !step.ok)).toEqual([]);
    expect(report.steps.map((step) => step.name)).toEqual(
      expect.arrayContaining(['library', 'video', 'media'])
    );
    expect(JSON.stringify(report)).not.toContain(fixture.device.code);
  });

  it('fails the library step with a wrong code', async () => {
    const { origin } = await start();
    const report = await runHeadsetCheck({
      baseUrl: origin,
      mode: 'deovr',
      username: 'viewer',
      code: 'WRONG',
    });
    expect(report.ok).toBe(false);
    expect(report.steps[0]).toMatchObject({ name: 'library', ok: false });
  });
});

describe.each(['heresphere', 'deovr'])('headset-client %s guards', (mode) => {
  it('does not open hls when a scene has no direct media', async () => {
    const { fixture, origin } = await start({ renditionWidth: 8000 });
    const report = await runHeadsetCheck({
      baseUrl: origin,
      mode,
      username: 'viewer',
      code: fixture.device.code,
    });
    expect(fixture.playback.streamScene).not.toHaveBeenCalled();
    expect(report.steps.filter((step) => !step.ok)).toEqual([]);
    expect(report.steps.filter((step) => step.name === 'media')).toEqual(
      expect.arrayContaining([expect.objectContaining({ detail: 'hls only, not opened' })])
    );
  });

  it('fails when no scene listed any media', async () => {
    const { fixture, origin } = await start();
    const details = fixture.catalog.getSceneDetails.getMockImplementation();
    fixture.catalog.getSceneDetails.mockImplementation(async (id) => {
      const result = await details(id);
      if (result.scene) {
        for (const edition of result.scene.editions)
          for (const presentation of edition.presentations)
            for (const rendition of presentation.renditions)
              rendition.availability = [{ available: false }];
      }
      return result;
    });
    const report = await runHeadsetCheck({
      baseUrl: origin,
      mode,
      username: 'viewer',
      code: fixture.device.code,
      maxScenes: 2,
    });
    expect(report.ok).toBe(false);
    expect(report.steps.at(-1)).toMatchObject({
      name: 'media',
      ok: false,
      detail: 'no scene in the first 2 listed media',
    });
  });

  it('never sends the credential to another origin', async () => {
    const { fixture, origin } = await start({}, { publicUrl: 'https://other.example' });
    const seen = [];
    const report = await runHeadsetCheck({
      baseUrl: origin,
      mode,
      username: 'viewer',
      code: fixture.device.code,
      fetchImpl: (url, init) => {
        seen.push(String(url));
        return fetch(url, init);
      },
    });
    expect(seen.filter((url) => !url.startsWith(origin))).toEqual([]);
    expect(report.steps).toEqual(
      expect.arrayContaining([
        expect.objectContaining({
          name: 'video',
          ok: false,
          detail: 'scene URL on another origin',
        }),
      ])
    );
    expect(report.ok).toBe(false);
  });

  it('prints no live grant in the media detail', async () => {
    const { fixture, origin } = await start();
    const report = await runHeadsetCheck({
      baseUrl: origin,
      mode,
      username: 'viewer',
      code: fixture.device.code,
    });
    const media = report.steps.filter((step) => step.name === 'media');
    expect(media.length).toBeGreaterThan(0);
    for (const entry of media) expect(entry.detail).not.toMatch(/\/m\/(?!<grant>)[^/]+\//);
  });
});

describe('parseHeadsetArgs', () => {
  it('reads the code from the environment only', () => {
    expect(
      parseHeadsetArgs(['--url', 'https://h.example', '--mode', 'heresphere', '--user', 'viewer'], {
        HEADSET_CODE: 'ABCD-1234',
      })
    ).toEqual({
      baseUrl: 'https://h.example',
      mode: 'heresphere',
      username: 'viewer',
      code: 'ABCD-1234',
      maxScenes: 3,
    });
  });
  it('refuses a missing code or an unknown mode', () => {
    expect(() =>
      parseHeadsetArgs(['--url', 'x', '--mode', 'heresphere', '--user', 'v'], {})
    ).toThrow(/usage/);
    expect(() =>
      parseHeadsetArgs(['--url', 'x', '--mode', 'other', '--user', 'v'], { HEADSET_CODE: 'c' })
    ).toThrow(/usage/);
  });
});
