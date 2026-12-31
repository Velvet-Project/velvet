import { describe, expect, it } from 'vitest';

import { searchesWhileTyping } from '../searchTyping';

describe('searchesWhileTyping', () => {
  it.each(['no', 'a b', '12', '海', '猫', 'あ', 'ア', '강', '강'.normalize('NFD'), '𠮷'])(
    'sends %s',
    (text) => {
      expect(searchesWhileTyping(text)).toBe(true);
    }
  );

  // ㄱ is a Korean letter on its way to a syllable; an emoji is one character of two code units.
  it.each(['', 'a', 'É', 'É'.normalize('NFD'), 'ж', '7', '%', 'ㄱ', '😀'])(
    'waits after "%s"',
    (text) => {
      expect(searchesWhileTyping(text)).toBe(false);
    }
  );
});
