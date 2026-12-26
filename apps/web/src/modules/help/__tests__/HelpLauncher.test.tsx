import React from 'react';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import HelpLauncher from '../HelpLauncher';
import { startHelpTour } from '../helpTour';

const getConfigSync = vi.hoisted(() => vi.fn());

vi.mock('../../../config/runtime', () => ({
  configService: {
    getConfigSync,
  },
}));

vi.mock('../helpTour', () => ({
  startHelpTour: vi.fn(async () => true),
}));

describe('HelpLauncher', () => {
  beforeEach(() => {
    getConfigSync.mockReturnValue({ VITE_ENABLE_HELP: false });
    vi.mocked(startHelpTour).mockClear();
  });

  it('does not render a help action when help is disabled', () => {
    render(<HelpLauncher />);

    expect(screen.queryByRole('button', { name: 'Start help tour' })).not.toBeInTheDocument();
  });

  it('starts the help tour when help is enabled and clicked', async () => {
    getConfigSync.mockReturnValue({ VITE_ENABLE_HELP: true });

    render(<HelpLauncher />);

    fireEvent.click(screen.getByRole('button', { name: 'Start help tour' }));

    await waitFor(() => {
      expect(startHelpTour).toHaveBeenCalledWith({ enabled: true });
    });
  });

  it('makes the button usable again when the tour cannot load', async () => {
    getConfigSync.mockReturnValue({ VITE_ENABLE_HELP: true });
    const warn = vi.spyOn(console, 'warn').mockImplementation(() => undefined);
    vi.mocked(startHelpTour).mockRejectedValueOnce(new TypeError('Failed to fetch'));

    render(<HelpLauncher />);
    const button = screen.getByRole('button', { name: 'Start help tour' });
    fireEvent.click(button);
    expect(button).toBeDisabled();
    await waitFor(() => expect(button).toBeEnabled());
    expect(warn).toHaveBeenCalledTimes(1);

    fireEvent.click(button);
    await waitFor(() => expect(startHelpTour).toHaveBeenCalledTimes(2));
    warn.mockRestore();
  });
});
