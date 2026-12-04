import React from 'react';
import { render } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import * as libraryIcons from '@vidstack/react/icons';

import * as playerIcons from '../playerIcons';

// The player draws these four from their paths alone; they must match the library's icons.
const names = [
  'SeekBackward10Icon',
  'SeekForward10Icon',
  'TheatreModeIcon',
  'TheatreModeExitIcon',
] as const;

describe('player icons', () => {
  it.each(names)('%s renders the same markup as the library icon', (name) => {
    const Library = libraryIcons[name];
    const Ours = playerIcons[name];
    for (const className of [undefined, 'vds-icon']) {
      const expected = render(<Library className={className} />).container.innerHTML;
      const actual = render(<Ours className={className} />).container.innerHTML;
      expect(expected).toContain('<path');
      expect(actual).toBe(expected);
    }
  });
});
