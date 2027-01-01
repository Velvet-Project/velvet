import { QueryObserver } from '@tanstack/react-query';
import { describe, expect, it } from 'vitest';

import {
  core,
  kept,
  LIBRARY,
  openPage,
  pass,
  SCENE,
  useResumeServer,
  watched,
} from './resumeServer';

// A click on a scene's title reads its position before the player is there (primeSceneResume.ts).
describe('a position kept in this browser and the read that a click starts', () => {
  useResumeServer();

  const clicked = async () => {
    const { captureAccount } = await import('../../user-data/accountState');
    const { queryClient } = await import('../../../platform/query/client');
    const { primeSceneResume } = await import('../primeSceneResume');
    const { sceneResumeQuery } = await import('../scenePlayback');
    const account = captureAccount();
    const before = core.requests.length;
    primeSceneResume(queryClient, account, LIBRARY, SCENE);
    return {
      reads: () => core.requests.slice(before).filter((request) => request.endsWith('/resume')),
      /** The player takes over; returns where it starts. */
      play: async () => {
        const player = new QueryObserver(queryClient, sceneResumeQuery(account, LIBRARY, SCENE));
        const stop = player.subscribe(() => undefined);
        await pass(1_600);
        const { data } = player.getCurrentResult();
        stop();
        return data?.kind === 'saved' ? data.seconds : data?.kind;
      },
    };
  };

  it('gives the player the kept one, with one read', async () => {
    const page = await watched();
    core.fail = 502;
    await page.save(60);
    core.fail = undefined;

    await openPage();
    const click = await clicked();
    await pass(300);
    expect(await click.play()).toBe(60);
    expect(click.reads()).toHaveLength(1);
  });

  it('gives it again when the click led nowhere and the scene is opened later', async () => {
    const page = await watched();
    core.fail = 502;
    await page.save(60);
    core.fail = undefined;

    await openPage();
    await clicked();
    await pass(5_000);
    expect(kept()).toEqual([SCENE]);
    expect(await (await clicked()).play()).toBe(60);
  });

  it('gives the one of another device that went on meanwhile', async () => {
    const page = await watched();
    core.fail = 502;
    await page.save(60);
    core.fail = undefined;
    await pass(60_000);
    core.put('alice', 90);

    await openPage();
    expect(await (await clicked()).play()).toBe(90);
    expect(kept()).toEqual([]);
  });

  it('in the same page: the last save fails, and the scene is opened again', async () => {
    const page = await watched();
    core.fail = 502;
    await page.save(60);
    core.fail = undefined;
    // Within ten seconds a click reads nothing early; later it does.
    for (const wait of [1_000, 15_000]) {
      await pass(wait);
      expect(await (await clicked()).play()).toBe(60);
    }
  });
});
