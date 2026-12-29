import React from 'react';
import { I18nProvider } from '@lingui/react';
import { i18n } from '@lingui/core';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { observeOfflineAccount, retireOfflineAccount } from '../../modules/user-data/accountState';
import ClipsSection from '../ClipsSection';
import { useAccountClips } from '../../platform/query/clipQueryOptions';
import SaveClipDialog from '../SaveClipDialog';
import SceneClips from '../SceneClips';
import type { Clip, ClipInput } from '../../platform/velvet/clipsSdk';
import { VelvetSdkError } from '../../platform/velvet/velvetSdkError';

function AccountClipsSection() {
  return <ClipsSection collection={useAccountClips()} />;
}

const server = vi.hoisted(() => ({
  available: true,
  atLimit: false,
  failList: false,
  stored: [] as Clip[],
  puts: [] as Array<{ id: string; body: ClipInput }>,
  deletes: [] as string[],
}));
vi.mock('../../platform/velvet/clipAvailability', () => ({
  clipsAvailable: async () => server.available,
}));
vi.mock('../../platform/velvet/clipsSdk', () => ({
  listClips: async () => {
    if (server.failList) throw new Error('unavailable');
    return server.stored;
  },
  putClip: async (id: string, body: ClipInput) => {
    if (server.atLimit)
      throw new VelvetSdkError(
        'The account already holds as many of these as it can.',
        'clip_limit_reached',
        { status: 409, method: 'PUT' },
        { category: 'clips', limit: 500 }
      );
    server.puts.push({ id, body });
    const at = '2026-11-19T12:00:00Z';
    const existing = server.stored.find((item) => item.id === id);
    const stored = { id, createdAt: existing?.createdAt ?? at, updatedAt: at, ...body } as Clip;
    server.stored = existing
      ? server.stored.map((item) => (item.id === id ? stored : item))
      : [...server.stored, stored];
    return stored;
  },
  deleteClip: async (id: string) => {
    server.deletes.push(id);
    server.stored = server.stored.filter((item) => item.id !== id);
  },
  newClipId: () => 'new-clip',
}));

const navigate = vi.fn();
vi.mock('@tanstack/react-router', async (original) => ({
  ...(await original<typeof import('@tanstack/react-router')>()),
  useNavigate: () => navigate,
  Link: ({ children }: { children: React.ReactNode }) => <a href="/collection">{children}</a>,
}));

const clip = (overrides: Partial<Clip>): Clip => ({
  id: 'clip-1',
  sceneId: 'scene-b',
  startMs: 754_000,
  endMs: 790_500,
  name: 'Beach day 12:34–13:10',
  createdAt: '2026-11-19T12:00:00Z',
  updatedAt: '2026-11-19T12:00:00Z',
  ...overrides,
});

const renderWithClient = (ui: React.ReactElement) =>
  render(
    <QueryClientProvider
      client={
        new QueryClient({
          defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
        })
      }
    >
      <I18nProvider i18n={i18n}>{ui}</I18nProvider>
    </QueryClientProvider>
  );

describe('saved clips', () => {
  beforeEach(() => {
    // Saved clips and searches are read for a signed-in account (see accountQueries).
    observeOfflineAccount('oidc\0https://auth.test\0viewer', 'v'.repeat(64));
    Object.assign(server, {
      available: true,
      atLimit: false,
      failList: false,
      stored: [],
      puts: [],
      deletes: [],
    });
    navigate.mockReset();
  });

  afterEach(() => retireOfflineAccount());

  describe('My Collection Clips', () => {
    it('is hidden when the server does not store clips', async () => {
      server.available = false;
      server.stored = [clip({})];
      const { container } = renderWithClient(<AccountClipsSection />);
      await waitFor(() => expect(container.innerHTML).toBe(''));
    });

    it('lists clips newest first with their range', async () => {
      server.stored = [
        clip({ id: 'old', name: 'Older', createdAt: '2026-11-18T12:00:00Z' }),
        clip({ id: 'new', name: 'Newer', createdAt: '2026-11-19T12:00:00Z' }),
      ];
      renderWithClient(<AccountClipsSection />);
      const section = await screen.findByRole('region', { name: 'Saved clips' });
      const rows = await within(section).findAllByRole('listitem');
      expect(rows.map((row) => within(row).getAllByRole('button')[0].textContent)).toEqual([
        'Newer12:34–13:10',
        'Older12:34–13:10',
      ]);
    });

    it("shows each clip's thumbnail by scene and moment, never by clip", async () => {
      server.stored = [
        clip({ id: 'first', name: 'First', createdAt: '2026-11-19T12:00:00Z' }),
        clip({ id: 'second', name: 'Second', createdAt: '2026-11-18T12:00:00Z' }),
        clip({ id: 'later', name: 'Later', startMs: 800_250, createdAt: '2026-11-17T12:00:00Z' }),
      ];
      renderWithClient(<AccountClipsSection />);
      const section = await screen.findByRole('region', { name: 'Saved clips' });
      await within(section).findAllByRole('listitem');
      const sources = within(section)
        .getAllByTestId('clip-thumbnail')
        .map((slot) => slot.querySelector('img')?.getAttribute('src'));
      expect(sources).toEqual([
        '/api/v1/scenes/scene-b/clip-thumbnails/754000',
        '/api/v1/scenes/scene-b/clip-thumbnails/754000',
        '/api/v1/scenes/scene-b/clip-thumbnails/800250',
      ]);
    });

    it('says how to save one when there are none', async () => {
      renderWithClient(<AccountClipsSection />);
      expect(await screen.findByText(/use Save clip to keep it here/)).toBeTruthy();
    });

    it('reports a list that could not be loaded', async () => {
      server.failList = true;
      renderWithClient(<AccountClipsSection />);
      expect((await screen.findByRole('alert')).textContent).toMatch(
        /Saved clips could not be loaded/
      );
    });

    it("opens a clip on its scene with only the range in the URL, never the clip's name", async () => {
      server.stored = [clip({ name: 'A private name' })];
      renderWithClient(<AccountClipsSection />);
      fireEvent.click(await screen.findByRole('button', { name: 'Play A private name' }));
      expect(navigate).toHaveBeenCalledWith({
        to: '/scene/$id',
        params: { id: 'scene-b' },
        search: { loopStart: 754_000, loopEnd: 790_500 },
      });
      expect(JSON.stringify(navigate.mock.calls)).not.toContain('private');
    });

    it('renames a clip by storing it again, as it was answered, under its ID', async () => {
      server.stored = [clip({})];
      renderWithClient(<AccountClipsSection />);
      fireEvent.click(
        await screen.findByRole('button', { name: 'More actions for Beach day 12:34–13:10' })
      );
      fireEvent.click(await screen.findByRole('button', { name: 'Rename' }));
      const input = screen.getByRole('textbox', { name: 'Name of Beach day 12:34–13:10' });
      fireEvent.change(input, { target: { value: '  The good part  ' } });
      fireEvent.click(screen.getByRole('button', { name: 'Save name' }));
      await screen.findByRole('button', { name: 'Play The good part' });
      expect(server.puts).toEqual([
        {
          id: 'clip-1',
          body: { sceneId: 'scene-b', startMs: 754_000, endMs: 790_500, name: 'The good part' },
        },
      ]);
    });

    it('refuses a name longer than the byte bound', async () => {
      server.stored = [clip({})];
      renderWithClient(<AccountClipsSection />);
      fireEvent.click(
        await screen.findByRole('button', { name: 'More actions for Beach day 12:34–13:10' })
      );
      fireEvent.click(await screen.findByRole('button', { name: 'Rename' }));
      fireEvent.change(screen.getByRole('textbox'), { target: { value: '夏'.repeat(67) } });
      expect(screen.getByText('This name is too long.')).toBeTruthy();
      expect(
        (screen.getByRole('button', { name: 'Save name' }) as HTMLButtonElement).disabled
      ).toBe(true);
    });

    it('deletes a clip only after asking', async () => {
      server.stored = [clip({})];
      renderWithClient(<AccountClipsSection />);
      fireEvent.click(
        await screen.findByRole('button', { name: 'More actions for Beach day 12:34–13:10' })
      );
      fireEvent.click(await screen.findByRole('button', { name: 'Delete' }));
      expect(screen.getByText('Delete this clip?')).toBeTruthy();
      expect(server.deletes).toEqual([]);
      fireEvent.click(screen.getByRole('button', { name: 'Delete' }));
      await waitFor(() => expect(server.deletes).toEqual(['clip-1']));
      expect(await screen.findByText(/use Save clip to keep it here/)).toBeTruthy();
    });
  });

  describe('the scene page', () => {
    it("lists only the scene's own clips and plays one in place", async () => {
      server.stored = [clip({ id: 'here', name: 'Here' }), clip({ id: 'there', sceneId: 'other' })];
      const onPlay = vi.fn();
      renderWithClient(<SceneClips sceneId="scene-b" onPlay={onPlay} />);
      const section = await screen.findByRole('region', { name: 'Saved clips' });
      expect(within(section).getAllByRole('listitem')).toHaveLength(1);
      fireEvent.click(within(section).getByRole('button', { name: 'Play Here' }));
      expect(onPlay).toHaveBeenCalledWith(expect.objectContaining({ id: 'here' }));
      expect(navigate).not.toHaveBeenCalled();
    });

    it('shows nothing for a scene without clips', async () => {
      server.stored = [clip({ sceneId: 'other' })];
      const { container } = renderWithClient(<SceneClips sceneId="scene-b" onPlay={vi.fn()} />);
      await waitFor(() => expect(server.stored).toHaveLength(1));
      expect(container.innerHTML).toBe('');
    });

    it("saves the A-B range under the scene's title and range, which can be renamed first", async () => {
      const onClose = vi.fn();
      renderWithClient(
        <SaveClipDialog
          sceneId="scene-b"
          sceneTitle="Beach day"
          range={{ startMs: 754_000, endMs: 790_500 }}
          onClose={onClose}
        />
      );
      const input = (await screen.findByRole('textbox', { name: 'Name' })) as HTMLInputElement;
      expect(input.value).toBe('Beach day 12:34–13:10');
      fireEvent.change(input, { target: { value: 'Best part' } });
      fireEvent.click(screen.getByRole('button', { name: 'Save' }));
      expect(await screen.findByText('Clip saved.')).toBeTruthy();
      expect(server.puts).toEqual([
        {
          id: 'new-clip',
          body: { sceneId: 'scene-b', startMs: 754_000, endMs: 790_500, name: 'Best part' },
        },
      ]);
      fireEvent.click(screen.getByRole('button', { name: 'Done' }));
      expect(onClose).toHaveBeenCalled();
    });

    it('says when the account already holds as many clips as it can', async () => {
      server.atLimit = true;
      renderWithClient(
        <SaveClipDialog
          sceneId="scene-b"
          sceneTitle="Beach day"
          range={{ startMs: 754_000, endMs: 790_500 }}
          onClose={vi.fn()}
        />
      );
      fireEvent.click(await screen.findByRole('button', { name: 'Save' }));
      expect((await screen.findByRole('alert')).textContent).toBe(
        'You already have 500 clips, the most an account can keep. Delete one in My Collection to save this one.'
      );
      expect(server.puts).toEqual([]);
    });

    it('is closed without a range', () => {
      renderWithClient(
        <SaveClipDialog sceneId="scene-b" sceneTitle="Beach day" range={null} onClose={vi.fn()} />
      );
      expect(screen.queryByRole('dialog')).toBeNull();
    });
  });
});
