import React from 'react';
import { I18nProvider } from '@lingui/react';
import { i18n } from '@lingui/core';
import { fireEvent, render, screen, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { TanStackRouterTestProvider } from '../../../test/TanStackRouterTestProvider';
import {
  ClampedDescription,
  SceneCredits,
  SceneFeatureBadges,
  SceneSpecGrid,
  StarringLine,
} from '../sceneDetailSections';

const renderWithProviders = (child: React.ReactNode) =>
  render(
    <I18nProvider i18n={i18n}>
      <TanStackRouterTestProvider initialEntries={['/scene/a']}>{child}</TanStackRouterTestProvider>
    </I18nProvider>
  );

describe('scene page sections', () => {
  it('clamps a long description and toggles the full text', async () => {
    const text = Array.from({ length: 6 }, (_, line) => `Line ${line + 1}`).join('\n');
    renderWithProviders(<ClampedDescription text={text} />);
    const toggle = await screen.findByRole('button', { name: 'Read full description' });
    const paragraph = document.getElementById(toggle.getAttribute('aria-controls') ?? '');
    expect(paragraph).toHaveClass('line-clamp-4');
    expect(toggle).toHaveAttribute('aria-expanded', 'false');

    fireEvent.click(toggle);
    expect(paragraph).not.toHaveClass('line-clamp-4');
    expect(screen.getByRole('button', { name: 'Show shorter description' })).toHaveAttribute(
      'aria-expanded',
      'true'
    );
    fireEvent.click(screen.getByRole('button', { name: 'Show shorter description' }));
    expect(paragraph).toHaveClass('line-clamp-4');
  });

  it('offers no toggle for a short description', async () => {
    renderWithProviders(<ClampedDescription text="A short one." />);
    expect(await screen.findByText('A short one.')).toBeInTheDocument();
    expect(screen.queryByRole('button')).toBeNull();
  });

  it('lists the spec rows it is given with their labels', async () => {
    renderWithProviders(
      <SceneSpecGrid
        specs={[
          { key: 'duration', value: '45:00' },
          { key: 'resolution', value: '8K, 4K' },
          { key: 'degree', value: '180°' },
        ]}
      />
    );
    const grid = await screen.findByTestId('scene-spec-grid');
    expect(within(grid).getByText('Duration').parentElement?.querySelector('dd')).toHaveTextContent(
      '45:00'
    );
    expect(within(grid).getByText('Resolution')).toBeInTheDocument();
    expect(within(grid).getByText('Degree')).toBeInTheDocument();
    expect(within(grid).queryByText('Format')).toBeNull();
  });

  it('makes Resolution a button that opens the version picker when there is one', async () => {
    let opened = 0;
    const specs = [{ key: 'resolution' as const, value: '8K, 4K' }];
    const { rerender } = renderWithProviders(
      <SceneSpecGrid specs={specs} onChooseVersion={() => (opened += 1)} />
    );
    const button = await screen.findByRole('button', { name: '8K, 4K, choose a version' });
    button.focus();
    expect(button).toHaveFocus();
    fireEvent.click(button);
    expect(opened).toBe(1);
    // Without a picker (one version) it is plain text.
    rerender(
      <I18nProvider i18n={i18n}>
        <TanStackRouterTestProvider initialEntries={['/scene/a']}>
          <SceneSpecGrid specs={specs} />
        </TanStackRouterTestProvider>
      </I18nProvider>
    );
    expect(await screen.findByText('8K, 4K')).toBeInTheDocument();
    expect(screen.queryByRole('button')).toBeNull();
  });

  it('shows the interactive badge and position badges without any binding control', async () => {
    renderWithProviders(
      <SceneFeatureBadges
        interactive
        positions={[{ group: 'riding', tags: ['Cowgirl', 'Reverse Cowgirl'] }]}
      />
    );
    expect(await screen.findByTestId('interactive-script-badge')).toHaveTextContent(
      'Interactive script'
    );
    expect(screen.getByText('Cowgirl').closest('li')).toHaveAttribute(
      'title',
      'Cowgirl, Reverse Cowgirl'
    );
    expect(screen.queryByRole('button')).toBeNull();
    expect(screen.queryByRole('combobox')).toBeNull();
  });

  it('makes a position chip with a section a button named for where it goes', async () => {
    const jumped: string[] = [];
    renderWithProviders(
      <SceneFeatureBadges
        interactive
        positions={[
          { group: 'riding', tags: ['Cowgirl', 'Reverse Cowgirl'] },
          { group: 'lying', tags: ['Missionary'] },
        ]}
        jumpTargets={{ riding: 812 }}
        onJump={(group) => jumped.push(group)}
      />
    );
    const chip = await screen.findByRole('button', { name: 'Cowgirl, jump to 13:32' });
    // The visible label starts the name; the tooltip with the tag names stays.
    expect(chip).toHaveTextContent(/^Cowgirl/);
    expect(within(chip).getByText('13:32')).toBeVisible();
    expect(chip).not.toHaveAttribute('aria-label');
    expect(chip).toHaveAttribute('title', 'Cowgirl, Reverse Cowgirl');
    expect(chip).toHaveClass('min-h-11', 'min-w-11', 'focus-visible:ring-2');
    // No smaller minimum for the stylesheet's order to pick instead of the 44 px one.
    expect([...chip.classList].filter((name) => name.startsWith('min-h-'))).toEqual(['min-h-11']);
    expect([...chip.classList].filter((name) => name.startsWith('min-w-'))).toEqual(['min-w-11']);
    chip.focus();
    expect(chip).toHaveFocus();
    fireEvent.click(chip);
    expect(jumped).toEqual(['riding']);
    // Missionary has no section: a plain badge, as before. The interactive badge is unchanged.
    expect(screen.getByText('Missionary').closest('li')).toHaveAttribute('title', 'Missionary');
    expect(screen.getAllByRole('button')).toHaveLength(1);
    expect(screen.getByTestId('interactive-script-badge').tagName).toBe('LI');
  });

  it('renders nothing without features or performers', () => {
    const { container } = renderWithProviders(
      <>
        <SceneFeatureBadges interactive={false} positions={[]} />
        <StarringLine performers={[]} />
      </>
    );
    expect(container.querySelector('ul, p')).toBeNull();
  });

  it('links each starring performer', async () => {
    renderWithProviders(
      <StarringLine
        performers={[
          { id: 'p1', name: 'Ada' },
          { id: 'p2', name: 'Bea' },
        ]}
      />
    );
    expect(await screen.findByRole('link', { name: 'Ada' })).toHaveAttribute(
      'href',
      '/performer/p1'
    );
    expect(screen.getByRole('link', { name: 'Bea' }).closest('p')).toHaveTextContent(
      'Starring Ada, Bea'
    );
  });

  it('previews four film performers and toggles the remaining links in order', async () => {
    const performers = ['Ada', 'Bea', 'Cal', 'Dee', 'Eve'].map((name) => ({ id: name, name }));
    renderWithProviders(<StarringLine film performers={performers} />);
    const toggle = await screen.findByRole('button', { name: 'View full cast' });
    expect(toggle).toHaveAttribute('aria-expanded', 'false');
    expect(screen.getAllByRole('link').map((link) => link.textContent)).toEqual([
      'Ada',
      'Bea',
      'Cal',
      'Dee',
    ]);
    fireEvent.click(toggle);
    expect(screen.getByRole('link', { name: 'Eve' })).toHaveAttribute('href', '/performer/Eve');
    expect(toggle).toHaveAttribute('aria-expanded', 'true');
    fireEvent.click(toggle);
    expect(screen.queryByText('Eve')).toBeNull();
  });

  it.each([
    [true, 4],
    [false, 5],
  ] as const)(
    'shows all credits without a toggle for film=%s and %i performers',
    async (film, count) => {
      const performers = Array.from({ length: count }, (_, i) => ({
        id: String(i),
        name: String(i),
      }));
      renderWithProviders(<StarringLine film={film} performers={performers} />);
      expect(await screen.findAllByRole('link')).toHaveLength(count);
      expect(screen.queryByRole('button')).toBeNull();
    }
  );

  it('groups cast and crew and links only credits Core matched to a performer', async () => {
    const cast = Array.from({ length: 14 }, (_, index) => ({
      role: 'cast' as const,
      name: `Actor ${index + 1}`,
    }));
    renderWithProviders(
      <SceneCredits
        credits={[
          {
            role: 'cast',
            name: 'Lead Actor',
            character: 'Captain',
            performerId: '00000000-0000-4000-8000-000000000007',
          },
          ...cast,
          { role: 'director', name: 'Director One' },
          { role: 'writer', name: 'Writer One' },
        ]}
      />
    );
    const section = await screen.findByRole('region', { name: 'Cast and crew' });
    expect(within(section).getByRole('link', { name: 'Lead Actor' })).toHaveAttribute(
      'href',
      '/performer/00000000-0000-4000-8000-000000000007'
    );
    expect(within(section).getByText('as Captain')).toBeTruthy();
    expect(within(section).queryByRole('link', { name: 'Director One' })).toBeNull();
    expect(within(section).getByText('Directed by')).toBeTruthy();
    expect(within(section).getByText('Written by')).toBeTruthy();
    expect(within(section).queryByText('Actor 14')).toBeNull();
    fireEvent.click(within(section).getByRole('button', { name: 'Show full cast' }));
    expect(within(section).getByText('Actor 14')).toBeTruthy();
  });
});
