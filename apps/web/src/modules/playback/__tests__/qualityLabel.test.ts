import { describe, expect, it } from 'vitest';
import { qualityLabel } from '../qualityLabel';

describe('qualityLabel', () => {
  it('names flat video by height and VR by its K name', () => {
    expect(qualityLabel(1920, 1080, false)).toBe('1080p');
    expect(qualityLabel(8192, 4096, true)).toBe('8K');
    expect(qualityLabel(5760, 2880, true)).toBe('5.7K');
    expect(qualityLabel(4096, 2048, true)).toBe('4K');
    expect(qualityLabel(2880, 1440, true)).toBe('1440p');
    expect(qualityLabel(0, 0, false)).toBe('');
  });
});
