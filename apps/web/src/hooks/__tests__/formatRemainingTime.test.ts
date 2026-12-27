import { describe, expect, it } from 'vitest';
import { formatRemainingTime } from '../formatRemainingTime';

describe('formatRemainingTime', () => {
  it('formats remaining playback time through the translation catalog', () => {
    expect(formatRemainingTime(0)).toBe('');
    expect(formatRemainingTime(12 * 60 + 30)).toBe('12m left');
    expect(formatRemainingTime(65 * 60)).toBe('1h 5m left');
  });
});
