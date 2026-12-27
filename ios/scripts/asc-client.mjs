import { createHash, sign } from 'node:crypto';
import { createReadStream } from 'node:fs';
import { open, stat } from 'node:fs/promises';
import { basename } from 'node:path';
import { setTimeout as sleep } from 'node:timers/promises';

export const DEFAULT_API_BASE_URL = 'https://api.appstoreconnect.apple.com';
export const KNOWN_CLOUD_BUILD_MAXIMUM = 2;
export const DEFAULT_TIMEOUT_MS = 30 * 60 * 1000;
export const DEFAULT_POLL_INTERVAL_MS = 5000;
export const DEFAULT_BETA_LOCALE = 'en-US';

function base64url(value) {
  return Buffer.from(value).toString('base64url');
}

export function createJwt({
  keyId,
  privateKeyP8,
  issuerId = '',
  nowSeconds = Math.floor(Date.now() / 1000),
  lifetimeSeconds = 600,
}) {
  if (!keyId || !privateKeyP8) throw new Error('ASC key ID and private key are required');
  if (!Number.isInteger(lifetimeSeconds) || lifetimeSeconds < 1 || lifetimeSeconds > 1200) {
    throw new Error('ASC JWT lifetime must be between 1 and 1200 seconds');
  }
  const header = base64url(JSON.stringify({ alg: 'ES256', kid: keyId, typ: 'JWT' }));
  const payload = {
    iat: nowSeconds,
    exp: nowSeconds + lifetimeSeconds,
    aud: 'appstoreconnect-v1',
  };
  if (issuerId.trim()) payload.iss = issuerId.trim();
  else payload.sub = 'user';
  const encodedPayload = base64url(JSON.stringify(payload));
  const unsigned = `${header}.${encodedPayload}`;
  const signature = sign('sha256', Buffer.from(unsigned), {
    key: privateKeyP8,
    dsaEncoding: 'ieee-p1363',
  }).toString('base64url');
  return `${unsigned}.${signature}`;
}

export function parseBuildNumber(value) {
  const text = String(value ?? '');
  if (!/^[0-9]+$/.test(text)) return null;
  const parsed = Number(text);
  return Number.isSafeInteger(parsed) && parsed >= 0 ? parsed : null;
}

export function queryPath(path, parameters) {
  const query = new URLSearchParams(parameters);
  return `${path}?${query}`;
}

export async function pollUntil({ timeoutMs, intervalMs, timeoutMessage, tick }) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() <= deadline) {
    const value = await tick();
    if (value !== undefined) return value;
    await sleep(intervalMs);
  }
  throw new Error(timeoutMessage);
}

export class AscClient {
  constructor({ keyId, privateKeyP8, issuerId = '', baseUrl = DEFAULT_API_BASE_URL }) {
    this.keyId = keyId;
    this.privateKeyP8 = privateKeyP8;
    this.issuerId = issuerId;
    this.baseUrl = new URL(baseUrl);
    this.cachedToken = null;
  }

  token() {
    const now = Math.floor(Date.now() / 1000);
    if (this.cachedToken && this.cachedToken.expiresAt - now > 60) {
      return this.cachedToken.value;
    }
    const value = createJwt({
      keyId: this.keyId,
      privateKeyP8: this.privateKeyP8,
      issuerId: this.issuerId,
      nowSeconds: now,
    });
    this.cachedToken = { value, expiresAt: now + 600 };
    return value;
  }

  async request(path, { method = 'GET', body } = {}) {
    const url = new URL(path, this.baseUrl);
    if (url.origin !== this.baseUrl.origin) {
      throw new Error('Refusing to send ASC credentials to a different origin');
    }
    const headers = {
      Accept: 'application/json',
      Authorization: `Bearer ${this.token()}`,
    };
    if (body !== undefined) headers['Content-Type'] = 'application/json';
    const response = await fetch(url, {
      method,
      headers,
      body: body === undefined ? undefined : JSON.stringify(body),
    });
    const text = await response.text();
    let payload = null;
    if (text) {
      try {
        payload = JSON.parse(text);
      } catch {
        if (response.ok) throw new Error(`ASC returned non-JSON response (${response.status})`);
      }
    }
    if (!response.ok) {
      const detail = payload?.errors?.map((error) => error.detail || error.title).filter(Boolean).join('; ');
      throw new Error(`ASC ${method} ${url.pathname} failed (${response.status})${detail ? `: ${detail}` : ''}`);
    }
    return payload ?? {};
  }

  async listAll(path) {
    const resources = [];
    let next = path;
    while (next) {
      const page = await this.request(next);
      if (!Array.isArray(page.data)) throw new Error('ASC list response is missing data');
      resources.push(...page.data);
      next = page.links?.next || null;
    }
    return resources;
  }

  async findApp(bundleId) {
    const path = queryPath('/v1/apps', {
      'filter[bundleId]': bundleId,
      'fields[apps]': 'bundleId,name',
      limit: '2',
    });
    const response = await this.request(path);
    if (!Array.isArray(response.data) || response.data.length !== 1) {
      throw new Error(`Expected exactly one ASC app for bundle ID ${bundleId}; found ${response.data?.length ?? 0}`);
    }
    return response.data[0];
  }
}

async function maximumBuildNumbers(client, appId) {
  const buildsPath = queryPath('/v1/builds', {
    'filter[app]': appId,
    'fields[builds]': 'version',
    limit: '200',
  });
  const uploadsPath = queryPath(`/v1/apps/${appId}/buildUploads`, {
    'fields[buildUploads]': 'cfBundleVersion',
    limit: '200',
  });
  const [builds, uploads] = await Promise.all([
    client.listAll(buildsPath),
    client.listAll(uploadsPath),
  ]);
  const values = [...builds, ...uploads]
    .map((resource) => parseBuildNumber(resource.attributes?.version ?? resource.attributes?.cfBundleVersion))
    .filter((value) => value !== null);
  return values.reduce((maximum, value) => Math.max(maximum, value), KNOWN_CLOUD_BUILD_MAXIMUM);
}

export async function nextBuildNumber(client, bundleId, override = '') {
  const app = await client.findApp(bundleId);
  const maximum = await maximumBuildNumbers(client, app.id);
  if (override !== '') {
    const selected = parseBuildNumber(override);
    if (selected === null || selected < 1) throw new Error('Manual build number must be a positive integer');
    if (selected <= maximum) {
      throw new Error(`Build number ${selected} is not greater than the observed ASC maximum ${maximum}`);
    }
    return selected;
  }
  return maximum + 1;
}

async function fileHashes(path) {
  const md5 = createHash('md5');
  const sha256 = createHash('sha256');
  for await (const chunk of createReadStream(path)) {
    md5.update(chunk);
    sha256.update(chunk);
  }
  return { md5: md5.digest('hex'), sha256: sha256.digest('hex') };
}

async function executeUploadOperation(ipaPath, operation) {
  const { url, method = 'PUT', offset = 0, length, partNumber, requestHeaders = [] } = operation;
  if (!url || !Number.isSafeInteger(offset) || !Number.isSafeInteger(length) || length < 1) {
    throw new Error('ASC returned an invalid upload operation');
  }
  const headers = {};
  for (const header of requestHeaders) {
    if (!header.name || header.value === undefined) throw new Error('ASC returned an invalid upload header');
    headers[header.name] = header.value;
  }
  const handle = await open(ipaPath, 'r');
  try {
    const buffer = Buffer.alloc(length);
    const { bytesRead } = await handle.read(buffer, 0, length, offset);
    if (bytesRead !== length) {
      const label = partNumber == null ? '' : ` ${partNumber}`;
      throw new Error(`Could not read upload chunk${label}`);
    }
    const response = await fetch(url, { method, headers, body: buffer, redirect: 'error' });
    await response.arrayBuffer();
    if (!response.ok) throw new Error(`IPA chunk ${partNumber ?? '?'} upload failed (${response.status})`);
  } finally {
    await handle.close();
  }
}

export async function uploadIpa({
  client,
  bundleId,
  version,
  buildNumber,
  ipaPath,
  timeoutMs = DEFAULT_TIMEOUT_MS,
  pollIntervalMs = DEFAULT_POLL_INTERVAL_MS,
}) {
  if (!/^[0-9]+\.[0-9]+\.[0-9]+$/.test(version)) throw new Error('Version must use X.Y.Z form');
  if (parseBuildNumber(buildNumber) === null || parseBuildNumber(buildNumber) < 1) {
    throw new Error('Build number must be a positive integer');
  }
  const fileStat = await stat(ipaPath);
  if (!fileStat.isFile() || fileStat.size < 1) throw new Error('IPA is empty or not a regular file');
  const app = await client.findApp(bundleId);
  const writeResource = (path, method, data) => client.request(path, { method, body: { data } });
  const created = await writeResource('/v1/buildUploads', 'POST', {
    type: 'buildUploads',
    attributes: {
      cfBundleShortVersionString: version,
      cfBundleVersion: String(buildNumber),
      platform: 'IOS',
    },
    relationships: { app: { data: { type: 'apps', id: app.id } } },
  });
  const uploadId = created.data?.id;
  if (!uploadId) throw new Error('ASC did not return a build upload ID');
  const reservation = await writeResource('/v1/buildUploadFiles', 'POST', {
    type: 'buildUploadFiles',
    attributes: {
      assetType: 'ASSET',
      fileName: basename(ipaPath),
      fileSize: fileStat.size,
      uti: 'com.apple.ipa',
    },
    relationships: { buildUpload: { data: { type: 'buildUploads', id: uploadId } } },
  });
  const fileId = reservation.data?.id;
  const operations = reservation.data?.attributes?.uploadOperations;
  if (!fileId || !Array.isArray(operations) || operations.length === 0) {
    throw new Error(`ASC build upload ${uploadId} returned no file upload operations`);
  }
  for (const operation of operations) await executeUploadOperation(ipaPath, operation);
  const hashes = await fileHashes(ipaPath);
  await writeResource(`/v1/buildUploadFiles/${fileId}`, 'PATCH', {
    type: 'buildUploadFiles',
    id: fileId,
    attributes: {
      uploaded: true,
      sourceFileChecksums: { composite: { algorithm: 'MD5', hash: hashes.md5 } },
    },
  });

  return pollUntil({
    timeoutMs,
    intervalMs: pollIntervalMs,
    timeoutMessage: `ASC build upload ${uploadId} did not reach COMPLETE within ${timeoutMs}ms; inspect it before retrying`,
    tick: async () => {
      const current = await client.request(queryPath(`/v1/buildUploads/${uploadId}`, {
        'fields[buildUploads]': 'state',
      }));
      const state = current.data?.attributes?.state?.state;
      if (state === 'COMPLETE') {
        return { uploadId, fileId, state, appId: app.id, bundleId, version, buildNumber: String(buildNumber), ipaSha256: hashes.sha256 };
      }
      if (state === 'FAILED') {
        const details = current.data?.attributes?.state?.errors ?? [];
        throw new Error(`ASC build upload ${uploadId} FAILED: ${JSON.stringify(details)}`);
      }
      if (state !== 'AWAITING_UPLOAD' && state !== 'PROCESSING') {
        throw new Error(`ASC build upload ${uploadId} returned unknown state ${String(state)}`);
      }
      return undefined;
    },
  });
}
