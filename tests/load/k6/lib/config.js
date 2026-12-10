// Shared configuration and HTTP/UUID helpers for AR-IMMS k6 Control Plane load tests.

export function baseUrl() {
  return (__ENV.CORE_API_URL || 'http://127.0.0.1:3000').replace(/\/+$/, '');
}

export function requireToken() {
  const token = (__ENV.CORE_TOKEN || '').trim();
  if (!token) {
    throw new Error('CORE_TOKEN environment variable is required');
  }
  return token;
}

export function uuidv4() {
  const hex = '0123456789abcdef';
  let out = '';
  for (let i = 0; i < 36; i++) {
    if (i === 8 || i === 13 || i === 18 || i === 23) {
      out += '-';
    } else if (i === 14) {
      out += '4';
    } else if (i === 19) {
      out += hex[(Math.floor(Math.random() * 16) & 0x3) | 0x8];
    } else {
      out += hex[Math.floor(Math.random() * 16)];
    }
  }
  return out;
}

export function authHeaders(extra = {}) {
  return Object.assign(
    {
      Authorization: `Bearer ${requireToken()}`,
      'Content-Type': 'application/json',
    },
    extra,
  );
}

export function idempotencyHeaders(extra = {}) {
  return authHeaders(
    Object.assign(
      {
        'Idempotency-Key': uuidv4(),
      },
      extra,
    ),
  );
}

export function parseJson(res) {
  try {
    return JSON.parse(res.body);
  } catch (_) {
    return null;
  }
}

export function unwrapData(res) {
  const parsed = parseJson(res);
  if (parsed && typeof parsed === 'object' && parsed.data !== undefined) {
    return parsed.data;
  }
  return parsed;
}

export function parseTargetAgentIds() {
  const raw = (__ENV.TARGET_AGENT_IDS || '').trim();
  if (!raw) {
    return [];
  }
  return raw
    .split(',')
    .map((s) => s.trim())
    .filter((s) => s.length > 0);
}

export function pageLimit(fallback = 25) {
  const parsed = Number(__ENV.PAGE_LIMIT || fallback);
  if (!Number.isFinite(parsed) || parsed < 1) {
    return fallback;
  }
  return Math.min(50, Math.floor(parsed));
}
