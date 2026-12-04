import { EventEmitter } from 'events';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { requestLogger } from '../logger.js';

class MockResponse extends EventEmitter {
  constructor(statusCode = 200) {
    super();
    this.statusCode = statusCode;
    this.headers = {};
  }

  setHeader(key, value) {
    this.headers[key.toLowerCase()] = value;
  }

  getHeader(key) {
    return this.headers[key.toLowerCase()];
  }

  send(data) {
    if (typeof data === 'string') {
      this.setHeader('content-length', String(data.length));
    } else if (Buffer.isBuffer(data)) {
      this.setHeader('content-length', String(data.length));
    }
    this.emit('finish');
    return this;
  }

  json(data) {
    const body = JSON.stringify(data);
    this.setHeader('content-length', String(body.length));
    return this.send(body);
  }
}

describe('requestLogger', () => {
  beforeEach(() => {
    vi.restoreAllMocks();
    vi.spyOn(console, 'log').mockImplementation(() => {});
    vi.spyOn(console, 'warn').mockImplementation(() => {});
    vi.spyOn(console, 'error').mockImplementation(() => {});
  });

  it('does not log successful responses', () => {
    const req = { method: 'GET', path: '/api/user/history', ip: '127.0.0.1' };
    const res = new MockResponse(200);
    const next = vi.fn();

    requestLogger(req, res, next);
    res.json({ ok: true });

    expect(next).toHaveBeenCalledTimes(1);
    expect(console.log).not.toHaveBeenCalled();
    expect(console.warn).not.toHaveBeenCalled();
    expect(console.error).not.toHaveBeenCalled();
  });

  it('does not log 4xx (only actual 5xx server errors)', () => {
    const req = { method: 'GET', path: '/media/scene/missing_thumbs.vtt', ip: '127.0.0.1' };
    const res = new MockResponse(404);

    requestLogger(req, res, () => {});
    res.json({ error: 'Not found' });

    expect(console.warn).not.toHaveBeenCalled();
    expect(console.error).not.toHaveBeenCalled();
    expect(console.log).not.toHaveBeenCalled();
  });
});

describe('logError sanitization', () => {
  it('redacts device credentials and media grants passed as query parameters', async () => {
    const { logError } = await import('../logger.js');
    const spy = vi.spyOn(console, 'error').mockImplementation(() => {});

    logError('DeoVR failed for /deovr/video/1?token=alice%3Aabcd-efgh&playSessionId=s.proof', {
      route: '/jellyfin/Videos/1/stream?api_key=alice:abcd-efgh',
    });

    const output = spy.mock.calls.flat().join('\n');
    expect(output).not.toContain('abcd-efgh');
    expect(output).not.toContain('s.proof');
    spy.mockRestore();
  });

  it('redacts a HereSphere auth-token wherever a logged object carries it', async () => {
    const { logError } = await import('../logger.js');
    const spy = vi.spyOn(console, 'error').mockImplementation(() => {});

    logError('HereSphere failed', { headers: { 'auth-token': 'viewer:abcd-efgh-jkmn' } });

    expect(spy.mock.calls.flat().join('\n')).not.toContain('abcd-efgh-jkmn');
    spy.mockRestore();
  });

  // A TMDB v3 API Key travels as `api_key` in the query. Should a TMDB URL with it
  // ever reach the gateway's access or error log, in a message, a URL field or a request path,
  // the key is redacted. Catches a TMDB-shaped URL (first or later parameter) slipping past the
  // query rules. A few synchronous calls, well under 50 ms.
  it('redacts a TMDB api_key wherever a logged URL carries it', async () => {
    const { logError, requestLogger } = await import('../logger.js');
    const spy = vi.spyOn(console, 'error').mockImplementation(() => {});
    const key = '0123456789abcdef0123456789abcdef';

    const res = new MockResponse(502);
    requestLogger({ method: 'GET', path: `/api/v1/metadata/check?api_key=${key}` }, res, () => {});
    res.json({ error: 'Bad gateway' });
    logError(`TMDB failed for https://api.themoviedb.org/3/movie/11?api_key=${key}`, {
      path: `/3/search/movie?query=Heat&api_key=${key}`,
      target: `https://api.themoviedb.org/3/search/movie?query=Heat&api_key=${key}`,
    });

    const output = spy.mock.calls.flat().join('\n');
    expect(output).not.toContain(key);
    spy.mockRestore();
  });
});

describe('bearer grants in paths', () => {
  it('redacts DeoVR media grants and playback grants carried in a path segment', async () => {
    const { logError, requestLogger } = await import('../logger.js');
    const spy = vi.spyOn(console, 'error').mockImplementation(() => {});
    const grant = 'eyJ2IjoyLCJ1IjoidXNlciJ9.c2lnbmF0dXJlLXNlY3JldA';

    // A synthetic 502 on a DeoVR media route: message and route carry the path.
    const res = new MockResponse(502);
    requestLogger(
      { method: 'GET', path: `/deovr/m/${grant}/hls/s/r/2160/x/immersive/quest3/master.m3u8` },
      res,
      () => {}
    );
    res.json({ error: 'Failed to load stream' });
    logError(`DeoVR stream error for /m/${grant}/Playback/s/resources/seg`, {
      url: `https://velvet.example/api/v1/playback-grants/${grant}/media.mp4`,
    });

    const output = spy.mock.calls.flat().join('\n');
    expect(output).not.toContain(grant);
    expect(output).not.toContain('c2lnbmF0dXJlLXNlY3JldA');
    expect(output).toContain('/deovr/m/***REDACTED***/hls/');
    expect(output).toContain('/playback-grants/***REDACTED***/media.mp4');
    spy.mockRestore();
  });

  it('redacts the HereSphere event grant in its path', async () => {
    const { logError } = await import('../logger.js');
    const spy = vi.spyOn(console, 'error').mockImplementation(() => {});
    const grant = 'eyJ2IjoyLCJ1IjoidXNlciJ9.ZXZlbnRzLXNlY3JldA';
    logError(`HereSphere event failed for /heresphere/e/${grant}`, {
      route: `/heresphere/e/${grant}`,
    });
    const output = spy.mock.calls.flat().join('\n');
    expect(output).not.toContain('ZXZlbnRzLXNlY3JldA');
    expect(output).toContain('/heresphere/e/***REDACTED***');
    spy.mockRestore();
  });
});

describe('every bearer path segment', () => {
  it('redacts the VR Hub event grant and handoff handle, also mount-relative', async () => {
    const { logError, requestLogger } = await import('../logger.js');
    const spy = vi.spyOn(console, 'error').mockImplementation(() => {});
    const grant = 'eyJ2IjoyLCJ1IjoidXNlciJ9.aHViLWV2ZW50cy1zZWNyZXQ';
    const handle = 'a'.repeat(31) + 'f';
    // The request log sees the path relative to the API's mount once the route answered.
    for (const path of [`/events/${grant}`, `/handoffs/${handle}`]) {
      const res = new MockResponse(502);
      requestLogger({ method: 'POST', path }, res, () => {});
      res.json({ error: 'request_failed' });
    }
    logError(`Headset API error for /api/headset/v1/events/${grant}`, {
      route: `/api/headset/v1/handoffs/${handle}`,
    });
    const output = spy.mock.calls.flat().join('\n');
    expect(output).not.toContain('aHViLWV2ZW50cy1zZWNyZXQ');
    expect(output).not.toContain(handle);
    expect(output).toContain('/events/***REDACTED***');
    expect(output).toContain('/handoffs/***REDACTED***');
    expect(output).toContain('/api/headset/v1/events/***REDACTED***');
    expect(output).toContain('/api/headset/v1/handoffs/***REDACTED***');
    spy.mockRestore();
  });

  it('redacts external playback grants and every gateway route whose path carries a grant', async () => {
    const { logError } = await import('../logger.js');
    const { GATEWAY_ROUTES } = await import('../velvet-gateway-routes.js');
    const { BEARER_PATH_PARAMETERS } = await import('../bearer-path-segments.js');
    const spy = vi.spyOn(console, 'error').mockImplementation(() => {});
    const secret = 'c2VjcmV0LWJlYXJlci12YWx1ZQ';
    const bearerRoutes = GATEWAY_ROUTES.filter((route) =>
      BEARER_PATH_PARAMETERS.some((name) => route.path.includes(`{${name}}`))
    );
    // The routes the review named are among them.
    expect(bearerRoutes.map((route) => route.path)).toEqual(
      expect.arrayContaining([
        '/api/v1/external-playback/{grantId}',
        '/api/v1/playback-grants/{grant}/media.mp4',
      ])
    );
    for (const route of bearerRoutes) {
      let path = route.path;
      for (const name of BEARER_PATH_PARAMETERS) path = path.replace(`{${name}}`, secret);
      path = path.replace(/\{\w+\}/g, 'id-1');
      spy.mockClear();
      logError(`${route.method} ${path} failed`, { route: path });
      expect(spy.mock.calls.flat().join('\n'), route.path).not.toContain(secret);
    }
    spy.mockRestore();
  });
});

describe('LOG_LEVEL', () => {
  const originalLevel = process.env.LOG_LEVEL;

  beforeEach(() => {
    vi.restoreAllMocks();
    vi.spyOn(console, 'log').mockImplementation(() => {});
    vi.spyOn(console, 'warn').mockImplementation(() => {});
    vi.spyOn(console, 'error').mockImplementation(() => {});
  });

  afterEach(() => {
    if (originalLevel === undefined) delete process.env.LOG_LEVEL;
    else process.env.LOG_LEVEL = originalLevel;
  });

  const output = () =>
    [console.log, console.warn, console.error]
      .flatMap((spy) => vi.mocked(spy).mock.calls.flat())
      .join('\n');

  it('defaults to errors only', async () => {
    delete process.env.LOG_LEVEL;
    const logger = (await import('../logger.js')).default;

    logger.warn('warn line');
    logger.info('info line');
    logger.debug('debug line');
    logger.error('error line');

    expect(output()).toContain('error line');
    expect(output()).not.toMatch(/warn line|info line|debug line/);
  });

  // The gateway trust mode is a startup notice, visible without raising LOG_LEVEL.
  it('writes startup notices at the default level, labeled and redacted', async () => {
    delete process.env.LOG_LEVEL;
    const logger = (await import('../logger.js')).default;

    logger.notice('Gateway trust: behind one reverse proxy', { url: '/deovr?token=abc123' });

    const [line] = vi.mocked(console.log).mock.calls.flat();
    expect(JSON.parse(line)).toMatchObject({ level: 'notice' });
    expect(line).toContain('Gateway trust: behind one reverse proxy');
    expect(line).not.toContain('abc123');
  });

  it('treats an unknown level as the errors-only default', async () => {
    process.env.LOG_LEVEL = 'verbose';
    const logger = (await import('../logger.js')).default;

    logger.warn('warn line');
    logger.info('info line');

    expect(output()).toBe('');
  });

  it.each([
    ['warn', ['warn line'], ['info line', 'debug line']],
    ['info', ['warn line', 'info line'], ['debug line']],
    ['debug', ['warn line', 'info line', 'debug line'], []],
  ])('emits lines up to %s', async (level, shown, hidden) => {
    process.env.LOG_LEVEL = level;
    const logger = (await import('../logger.js')).default;

    logger.warn('warn line');
    logger.info('info line');
    logger.debug('debug line');

    for (const line of shown) expect(output()).toContain(line);
    for (const line of hidden) expect(output()).not.toContain(line);
  });

  it('never logs tokens or personal data at debug level', async () => {
    process.env.LOG_LEVEL = 'debug';
    const logger = (await import('../logger.js')).default;

    logger.debug('Signed in alice@example.com with Bearer eyJhbGciOi.secret', {
      email: 'bob@example.com',
      sub: 'user-subject-123',
      sid: 'oidc-session-456',
      nested: {
        access_token: 'access-789',
        refresh_token: 'refresh-000',
        note: 'carol@example.com',
      },
      cookie: 'velvet.session=s%3Aabc',
    });
    logger.info('Login error:', 'token=leaky-token-1 for dave@example.com');

    const text = output();
    for (const secret of [
      'alice@example.com',
      'eyJhbGciOi',
      'bob@example.com',
      'user-subject-123',
      'oidc-session-456',
      'access-789',
      'refresh-000',
      'carol@example.com',
      's%3Aabc',
      'leaky-token-1',
      'dave@example.com',
    ]) {
      expect(text).not.toContain(secret);
    }
  });

  it('logs 4xx responses at warn and successful responses at debug only', async () => {
    const { requestLogger } = await import('../logger.js');
    const respond = (status) => {
      const res = new MockResponse(status);
      requestLogger({ method: 'GET', path: '/api/x' }, res, () => {});
      res.json({});
    };

    process.env.LOG_LEVEL = 'warn';
    respond(404);
    respond(200);
    expect(console.warn).toHaveBeenCalledTimes(1);
    expect(console.log).not.toHaveBeenCalled();

    process.env.LOG_LEVEL = 'debug';
    respond(200);
    expect(console.log).toHaveBeenCalledTimes(1);
  });
});
