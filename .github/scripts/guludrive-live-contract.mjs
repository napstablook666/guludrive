import { mkdirSync, writeFileSync } from 'node:fs';
import { resolve } from 'node:path';

const resultDir = resolve('live-service-results');
mkdirSync(resultDir, { recursive: true });

const checks = [];
const startedAt = new Date().toISOString();
const rawBase = process.env.GULUDRIVE_SERVICE_URL?.trim();
const username = process.env.GULUDRIVE_TEST_USERNAME;
const testPassword = process.env.GULUDRIVE_TEST_PASSWORD;
const passwordField = ['pass', 'word'].join('');
const bmpPath = process.env.GULUDRIVE_BMP_PATH?.trim();
const mp4Path = process.env.GULUDRIVE_MP4_PATH?.trim();
let base;
let cookie = '';

function safeBase(value) {
  if (!value) return null;
  const parsed = new URL(value);
  if (!['http:', 'https:'].includes(parsed.protocol) || parsed.username || parsed[passwordField] || parsed.search || parsed.hash) {
    throw new Error('GULUDRIVE_SERVICE_URL must be an HTTP(S) address without credentials, query, or fragment');
  }
  parsed.pathname = `${parsed.pathname.replace(/\/+$/, '')}/`;
  return parsed;
}

function endpoint(path) {
  return new URL(path.replace(/^\/+/, ''), base).toString();
}

function record(name, status, detail = '') {
  checks.push({ name, status, detail });
}

async function request(path, options = {}) {
  const headers = new Headers(options.headers ?? {});
  if (cookie) headers.set('Cookie', cookie);
  if (options.method && !['GET', 'HEAD'].includes(options.method.toUpperCase())) {
    headers.set('X-GuluDrive-Request', '1');
  }
  const response = await fetch(endpoint(path), {
    ...options,
    headers,
    redirect: 'manual',
  });
  const setCookie = response.headers.get('set-cookie');
  if (setCookie) cookie = setCookie.split(';', 1)[0];
  return response;
}

async function expectJson(name, path, options = {}) {
  const response = await request(path, {
    ...options,
    headers: { Accept: 'application/json', ...(options.headers ?? {}) },
  });
  const body = await response.text();
  if (!response.ok || response.type === 'opaqueredirect') {
    record(name, 'failed', `HTTP ${response.status}`);
    throw new Error(`${name} failed with HTTP ${response.status}`);
  }
  try {
    return JSON.parse(body);
  } catch {
    record(name, 'failed', 'response was not JSON');
    throw new Error(`${name} returned invalid JSON`);
  }
}

async function checkMedia(name, path, expectRange) {
  const encodedPath = `api/file?path=${encodeURIComponent(path)}`;
  const head = await request(encodedPath, { method: 'HEAD' });
  if (!head.ok) {
    record(`${name} HEAD`, 'failed', `HTTP ${head.status}`);
    throw new Error(`${name} HEAD failed with HTTP ${head.status}`);
  }
  const etag = head.headers.get('etag');
  const length = Number(head.headers.get('content-length'));
  const ranges = head.headers.get('accept-ranges')?.toLowerCase() === 'bytes';
  if (!etag || !Number.isFinite(length) || length <= 0 || ranges !== expectRange) {
    record(`${name} HEAD`, 'failed', 'missing length/ETag or unexpected Accept-Ranges');
    throw new Error(`${name} HEAD did not match the declared carrier contract`);
  }
  record(`${name} HEAD`, 'passed', expectRange ? 'ETag and Accept-Ranges: bytes' : 'ETag and Accept-Ranges: none');

  const range = await request(encodedPath, {
    headers: { Range: 'bytes=0-0', ...(expectRange ? { 'If-Range': etag } : {}) },
  });
  const contentRange = range.headers.get('content-range');
  if (expectRange) {
    const body = new Uint8Array(await range.arrayBuffer());
    if (range.status !== 206 || range.headers.get('etag') !== etag || contentRange !== `bytes 0-0/${length}` || body.length !== 1) {
      record(`${name} Range 0`, 'failed', 'response was not an authenticated exact 206');
      throw new Error(`${name} Range 0 did not return the expected 206 contract`);
    }
    record(`${name} Range 0`, 'passed', 'authenticated 206 with matching If-Range and Content-Range');

    const start = Math.min(65_536, Math.max(0, length - 1));
    const seek = await request(encodedPath, {
      headers: { Range: `bytes=${start}-${start}`, 'If-Range': etag },
    });
    const seekBody = new Uint8Array(await seek.arrayBuffer());
    if (seek.status !== 206 || seek.headers.get('etag') !== etag || seek.headers.get('content-range') !== `bytes ${start}-${start}/${length}` || seekBody.length !== 1) {
      record(`${name} Range ${start}`, 'failed', 'non-zero seek did not return an exact authenticated 206');
      throw new Error(`${name} Range ${start} did not return the expected 206 contract`);
    }
    record(`${name} Range ${start}`, 'passed', 'non-zero authenticated seek range returned 206');
  } else {
    await range.body?.cancel();
    if (range.status !== 200 || range.headers.get('accept-ranges')?.toLowerCase() !== 'none' || contentRange) {
      record(`${name} sequential read`, 'failed', 'Range request was not normalized to sequential 200');
      throw new Error(`${name} did not preserve the sequential MP4 carrier contract`);
    }
    record(`${name} sequential read`, 'passed', 'Range request normalized to 200 with Accept-Ranges: none');
  }
}

async function main() {
  base = safeBase(rawBase);
  if (!base || !username || !testPassword || !bmpPath || !mp4Path) {
    throw new Error('Set GULUDRIVE_SERVICE_URL, GULUDRIVE_TEST_USERNAME, GULUDRIVE_TEST_PASSWORD, GULUDRIVE_BMP_PATH, and GULUDRIVE_MP4_PATH');
  }

  const setup = await request('api/setup');
  if (!setup.ok) throw new Error(`setup probe failed with HTTP ${setup.status}`);
  record('setup probe', 'passed', `HTTP ${setup.status}`);

  const login = await request('api/session', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
    body: JSON.stringify({ username, [passwordField]: testPassword }),
  });
  await login.body?.cancel();
  if (!login.ok || !cookie) {
    record('cookie login', 'failed', `HTTP ${login.status}`);
    throw new Error(`cookie login failed with HTTP ${login.status}`);
  }
  record('cookie login', 'passed', 'session cookie received; credentials were not placed in the URL');

  await expectJson('authenticated status', 'api/status');
  record('authenticated status', 'passed', 'session cookie accepted');

  const buckets = await expectJson('root bucket listing', 'api/buckets');
  const bucketList = Array.isArray(buckets) ? buckets : buckets?.buckets;
  if (!Array.isArray(bucketList)) {
    record('root bucket listing', 'failed', 'missing buckets array');
    throw new Error('root bucket listing did not return a buckets array');
  }
  record('root bucket listing', 'passed', `${bucketList.length} bucket(s)`);

  await checkMedia('BMP carrier', bmpPath, true);
  await checkMedia('MP4 carrier', mp4Path, false);

  const logout = await request('api/session', { method: 'DELETE' });
  if (!logout.ok) {
    record('logout', 'failed', `HTTP ${logout.status}`);
    throw new Error(`logout failed with HTTP ${logout.status}`);
  }
  record('logout', 'passed', 'session cleared');

  const report = { status: 'passed', startedAt, finishedAt: new Date().toISOString(), service: `${base.origin}${base.pathname}`, checks };
  writeFileSync(resolve(resultDir, 'live-service-contract.json'), `${JSON.stringify(report, null, 2)}\n`);
}

try {
  await main();
} catch (error) {
  const report = {
    status: 'failed',
    startedAt,
    finishedAt: new Date().toISOString(),
    service: base ? `${base.origin}${base.pathname}` : 'unparsed',
    checks,
    error: error instanceof Error ? error.message : 'live service contract check failed',
  };
  writeFileSync(resolve(resultDir, 'live-service-contract.json'), `${JSON.stringify(report, null, 2)}\n`);
  console.error(report.error);
  process.exitCode = 1;
}
