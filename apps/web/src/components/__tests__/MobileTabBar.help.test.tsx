import React from 'react';
import { render, screen } from '@testing-library/react';
import { TanStackRouterTestProvider as MemoryRouter } from '../../test/TanStackRouterTestProvider';
import { describe, expect, it, vi } from 'vitest';
import MobileTabBar from '../MobileTabBar';

vi.mock('../../app/context/SettingsProvider', () => ({
  useSettings: () => ({
    recommendationMode: 'off',
  }),
}));

vi.mock('../../app/context/CollectionsProvider', () => ({
  useCollectionsAvailability: () => ({ available: false, isLoading: false }),
}));

vi.mock('../MobileMoreSheet', () => ({
  default: () => null,
}));

describe('MobileTabBar Guided Help anchors', () => {
  it('marks mobile primary navigation for Standard Surface Basics', () => {
    render(
      <MemoryRouter renderDirect initialEntries={['/']}>
        <MobileTabBar />
      </MemoryRouter>
    );

    expect(screen.queryByRole('button', { name: /search/i })).not.toBeInTheDocument();
    expect(screen.getByRole('navigation', { name: 'Mobile navigation' })).toHaveAttribute(
      'data-help-tour',
      'mobile-primary-nav'
    );
  });
});
