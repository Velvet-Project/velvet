import { act, renderHook } from '@testing-library/react';
import { afterEach, expect, it } from 'vitest';

import {
  chooseAudioStream,
  chosenAudioStream,
  resetAudioStreamChoices,
  useChosenAudioStream,
} from '../audioStreamChoice';

afterEach(resetAudioStreamChoices);

it('keeps a pick per scene in memory and follows it', () => {
  const { result } = renderHook(() => useChosenAudioStream('scene-a'));
  expect(result.current).toBeUndefined();
  act(() => chooseAudioStream('scene-a', 2));
  expect(result.current).toBe(2);
  expect(chosenAudioStream('scene-b')).toBeUndefined();
  act(() => chooseAudioStream('scene-a', 0));
  expect(result.current).toBeUndefined();
  act(() => chooseAudioStream('scene-a', -1));
  expect(result.current).toBeUndefined();
});
