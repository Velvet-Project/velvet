import { describe, expect, it } from 'vitest';

import {
  getOidcBrowserLoginReturnTo,
  isBrowserEntryRequest,
  sanitizeAuthReturnTo,
} from '../auth-redirect.js';

const sanitizeReturnTo = (value) => {
  if (typeof value !== 'string' || !value.startsWith('/') || value.startsWith('//')) {
    return '/';
  }

  return value;
};

describe('auth redirect helpers', () => {
  it('rejects login and authentication routes as post-login destinations', () => {
    expect(sanitizeAuthReturnTo('/admin')).toBe('/admin');
    expect(sanitizeAuthReturnTo('/login')).toBe('/');
    expect(sanitizeAuthReturnTo('/login/')).toBe('/');
    expect(sanitizeAuthReturnTo('/auth')).toBe('/');
    expect(sanitizeAuthReturnTo('/login?returnTo=%2Fadmin')).toBe('/');
    expect(sanitizeAuthReturnTo('/auth/login?returnTo=%2Fadmin')).toBe('/');
    expect(sanitizeAuthReturnTo('//evil.test')).toBe('/');
    expect(sanitizeAuthReturnTo('/\\evil.test')).toBe('/');
    expect(sanitizeAuthReturnTo('/%5cevil.test')).toBe('/');
    expect(sanitizeAuthReturnTo('/safe\u0000path')).toBe('/');
  });

  it.each([
    '/.//evil.com',
    '/%2E//evil.com',
    '/%2e//evil.com',
    '/a/..//evil.com',
    '/a/%2E%2E//evil.com',
    '/./%2F/evil.com',
    '/%2F%2Fevil.com',
    '/%252F%252Fevil.com',
    '/\\evil.com',
    '/%5Cevil.com',
    '/%5cevil.com',
    '\t//evil.com',
    '%09//evil.com',
    '/\t/evil.com',
    '/%09/evil.com',
    '///evil.com',
    'https://evil.com',
    '/https://evil.com',
    'javascript:alert(1)',
    '/%0d%0a//evil.com',
  ])('never returns a protocol-relative or external destination for %j', (payload) => {
    const result = sanitizeAuthReturnTo(payload);
    expect(result.startsWith('/')).toBe(true);
    expect(result.startsWith('//')).toBe(false);
    // eslint-disable-next-line no-control-regex -- asserting control characters are absent.
    expect(result).not.toMatch(/[\\\u0000-\u001f\u007f]/);
    expect(new URL(result, 'https://velvet.invalid').origin).toBe('https://velvet.invalid');
  });

  it('keeps ordinary same-origin destinations with query and hash', () => {
    expect(sanitizeAuthReturnTo('/scene/123?t=10#player')).toBe('/scene/123?t=10#player');
    expect(sanitizeAuthReturnTo('/a/../settings')).toBe('/settings');
  });

  it('detects browser entry routes without catching health, API, or static asset requests', () => {
    expect(isBrowserEntryRequest({ method: 'GET', path: '/' })).toBe(true);
    expect(isBrowserEntryRequest({ method: 'GET', path: '/scene/123' })).toBe(true);
    for (const path of ['/healthz', '/healthz/', '/HEALTHZ']) {
      expect(isBrowserEntryRequest({ method: 'GET', path })).toBe(false);
    }
    expect(isBrowserEntryRequest({ method: 'GET', path: '/api/config' })).toBe(false);
    expect(isBrowserEntryRequest({ method: 'GET', path: '/heresphere' })).toBe(false);
    expect(isBrowserEntryRequest({ method: 'GET', path: '/heresphere/v/1' })).toBe(false);
    expect(isBrowserEntryRequest({ method: 'GET', path: '/assets/app.js' })).toBe(false);
    expect(isBrowserEntryRequest({ method: 'POST', path: '/' })).toBe(false);
  });

  it('preserves explicit login return targets and sanitizes unsafe values', () => {
    expect(
      getOidcBrowserLoginReturnTo(
        {
          path: '/login',
          originalUrl: '/login?returnTo=%2Fsettings',
          query: { returnTo: '/settings' },
        },
        sanitizeReturnTo
      )
    ).toBe('/settings');

    expect(
      getOidcBrowserLoginReturnTo(
        {
          path: '/login',
          originalUrl: '/login?returnTo=%2F%2Fevil.test',
          query: { returnTo: '//evil.test' },
        },
        sanitizeReturnTo
      )
    ).toBe('/');
  });

  it('uses the requested browser route as the post-login return target', () => {
    expect(
      getOidcBrowserLoginReturnTo(
        { path: '/scene/123', originalUrl: '/scene/123?tab=details', query: {} },
        sanitizeReturnTo
      )
    ).toBe('/scene/123?tab=details');
  });
});

it('keeps only the exact TV activation page out of automatic browser login', () => {
  for (const path of ['/activate', '/activate/'])
    expect(isBrowserEntryRequest({ method: 'GET', path })).toBe(false);
  for (const path of ['/activate/account', '/activated'])
    expect(isBrowserEntryRequest({ method: 'GET', path })).toBe(true);
});
