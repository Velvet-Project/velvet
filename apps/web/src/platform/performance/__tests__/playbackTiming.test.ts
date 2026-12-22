import { it, expect } from 'vitest';
import { mediaProtocol } from '../playbackTiming';

it('reports observed media transport only for an active same-origin transfer', () => {
  const origin = 'https://velvet.test';
  const name = origin + '/api/v1/playback-sessions/a/resources/0123456789abcdef';
  const protocol = (value: Partial<PerformanceResourceTiming>) =>
    mediaProtocol(
      { name, transferSize: 12345, nextHopProtocol: 'h3', ...value } as PerformanceResourceTiming,
      origin,
      'a'
    );
  expect(protocol({})).toBe('HTTP/3');
  expect(protocol({ nextHopProtocol: 'h2' })).toBe('HTTP/2');
  expect(protocol({ nextHopProtocol: '' })).toBeUndefined();
  expect(protocol({ transferSize: 0 })).toBeUndefined();
  expect(protocol({ name: name.replace('velvet.test', 'other.test') })).toBeUndefined();
  expect(protocol({ name: name.replace('/a/', '/ab/') })).toBeUndefined();
  expect(protocol({ name: origin + '/api/v1/playback-sessions/a/master.m3u8' })).toBeUndefined();
});
