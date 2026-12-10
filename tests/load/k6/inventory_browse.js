import http from 'k6/http';
import { check, sleep } from 'k6';
import { authHeaders, baseUrl, pageLimit, parseJson } from './lib/config.js';

export const options = {
  vus: __ENV.VUS ? Number(__ENV.VUS) : 25,
  duration: __ENV.DURATION || '60s',
  thresholds: {
    http_req_duration: ['p(95)<300'],
    http_req_failed: ['rate<0.01'],
  },
};

function extractNextCursor(body) {
  if (!body || typeof body !== 'object') {
    return null;
  }
  if (body.meta && body.meta.pagination && body.meta.pagination.next_cursor) {
    return body.meta.pagination.next_cursor;
  }
  if (body.pagination && body.pagination.next_cursor) {
    return body.pagination.next_cursor;
  }
  return null;
}

export default function () {
  const limit = pageLimit(25);
  const trustStatus = (__ENV.TRUST_STATUS || 'ACTIVE').trim();
  const maxPages = __ENV.MAX_PAGES ? Number(__ENV.MAX_PAGES) : 4;

  let cursor = null;
  for (let page = 0; page < maxPages; page++) {
    const queryParts = [`limit=${limit}`];
    if (trustStatus) {
      queryParts.push(`trust_status=${encodeURIComponent(trustStatus)}`);
    }
    if (cursor) {
      queryParts.push(`cursor=${encodeURIComponent(cursor)}`);
    }

    const url = `${baseUrl()}/api/v1/fleet/agents?${queryParts.join('&')}`;
    const res = http.get(url, { headers: authHeaders() });

    const body = parseJson(res);
    check(res, {
      'inventory status 200': (r) => r.status === 200,
      'inventory returns items array': () => Boolean(body && Array.isArray(body.data)),
    });

    cursor = extractNextCursor(body);
    if (!cursor) {
      break;
    }
  }

  sleep(0.1);
}
