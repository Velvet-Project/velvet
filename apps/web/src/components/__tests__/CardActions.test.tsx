import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { it, expect, vi, afterEach } from 'vitest';
import { loadActionPanel } from '../actionPanelChunk';
import CardActions from '../CardActions';

afterEach(() => vi.unstubAllGlobals());

it('fits a narrow screen, changes to a dropdown on resize, and closes on backdrop click', async () => {
  vi.stubGlobal('innerWidth', 390);
  const run = vi.fn();
  render(<CardActions title="Sample" actions={[{ label: 'Save', run }]} />);
  const trigger = screen.getByRole('button', { name: 'More actions for Sample' });
  fireEvent.click(trigger);
  const panel = await screen.findByRole('dialog');
  expect(panel).toHaveClass('w-full', 'bottom-0', 'sm:w-72', 'sm:bottom-auto');
  expect(panel.style.top).toBe('');
  const measure = vi.spyOn(trigger, 'getBoundingClientRect');
  vi.stubGlobal('innerWidth', 1280);
  fireEvent(window, new Event('resize'));
  expect(measure).toHaveBeenCalledOnce();
  expect(panel.style.top).toBe('8px');
  measure.mockClear();
  vi.stubGlobal('innerWidth', 390);
  fireEvent(window, new Event('resize'));
  expect(measure).not.toHaveBeenCalled();
  expect(panel.style.left).toBe('');
  expect(panel.style.top).toBe('');
  fireEvent.keyDown(panel, { key: 'ArrowDown' });
  expect(panel.contains(document.activeElement)).toBe(true);
  fireEvent.click(panel);
  expect(run).not.toHaveBeenCalled();
  expect(trigger).toHaveFocus();
  expect(trigger).toHaveAttribute('aria-expanded', 'false');
});

it('keeps failed actions open for retry and announces success', async () => {
  const run = vi.fn().mockRejectedValueOnce(new Error()).mockResolvedValueOnce(true);
  render(<CardActions title="Sample" actions={[{ label: 'Save', run, success: 'Saved' }]} />);
  fireEvent.click(screen.getByRole('button'));
  const action = await screen.findByRole('button', { name: 'Save' });
  fireEvent.click(action);
  expect(await screen.findByRole('alert')).toBeVisible();
  fireEvent.click(action);
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
  expect(screen.getByRole('status')).toHaveTextContent('Saved');
});

it('opens a preloaded menu on the first click without a Suspense delay', async () => {
  await loadActionPanel();
  render(<CardActions title="Ready" actions={[{ label: 'Save', run: vi.fn() }]} />);
  fireEvent.click(screen.getByRole('button', { name: 'More actions for Ready' }));
  expect(screen.getByRole('dialog', { name: 'Ready' })).toBeVisible();
});
