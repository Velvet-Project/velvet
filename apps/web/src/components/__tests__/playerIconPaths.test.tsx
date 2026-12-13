import React from 'react';
import { render } from '@testing-library/react';
import { expect, it, vi } from 'vitest';
import { defaultLayoutIcons } from '@vidstack/react/player/layouts/default';

it('renders the bundled playback icons as SVG paths without an HTML sink', () => {
  const setter = vi.spyOn(Element.prototype, 'innerHTML', 'set');
  try {
    const icons = Object.values(defaultLayoutIcons).flatMap((group) =>
      Object.values(group)
    ) as React.ElementType[];
    const { container } = render(
      <>
        {icons.map((Icon, i) => (
          <Icon key={i} />
        ))}
      </>
    );
    expect(icons.length).toBeGreaterThan(10);
    expect(container.querySelectorAll('svg')).toHaveLength(icons.length);
    for (const svg of container.querySelectorAll('svg'))
      expect(svg.querySelector('path[d]')).toBeTruthy();
    expect(setter).not.toHaveBeenCalled();
  } finally {
    setter.mockRestore();
  }
});
