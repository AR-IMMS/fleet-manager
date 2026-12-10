import http from 'k6/http';
import { check, sleep } from 'k6';
import { authHeaders, baseUrl, unwrapData } from './lib/config.js';

export const options = {
  vus: __ENV.VUS ? Number(__ENV.VUS) : 15,
  duration: __ENV.DURATION || '60s',
  thresholds: {
    http_req_duration: ['p(95)<1500'],
    http_req_failed: ['rate<0.01'],
  },
};

function buildComposerPayload(vu, iter) {
  const intervalSec = 10 + ((vu + iter) % 20);
  return {
    dry_run: true,
    description: `k6 composer burst vu=${vu} iter=${iter}`,
    composer_json: {
      schema_version: 'v1',
      receivers: [
        {
          type: 'host_metrics',
          config: {
            collection_interval: `${intervalSec}s`,
            scrapers: {
              cpu: {},
              memory: {},
              disk: {},
            },
          },
        },
      ],
      processors: [
        {
          type: 'memory_limiter',
          config: {
            check_interval: '5s',
            limit_mib: 256,
            spike_limit_mib: 64,
          },
        },
        {
          type: 'batch',
          config: {
            send_batch_size: 512,
            timeout: '5s',
          },
        },
      ],
      exporters: [
        {
          type: 'otlp_http',
          config: {
            endpoint: '${env:OTLP_HTTP_ENDPOINT}',
            headers: {
              Authorization: 'Bearer ${env:OTLP_TOKEN}',
            },
          },
        },
      ],
      pipelines: [
        {
          signal: 'metrics',
          receivers: ['host_metrics'],
          processors: ['memory_limiter', 'batch'],
          exporters: ['otlp_http'],
        },
      ],
    },
  };
}

export default function () {
  const url = `${baseUrl()}/api/v1/fleet/composer/compile`;
  const payload = JSON.stringify(buildComposerPayload(__VU, __ITER));
  const res = http.post(url, payload, { headers: authHeaders() });

  check(res, {
    'compile status 200': (r) => r.status === 200,
    'compile returns raw_yaml': (r) => {
      const data = unwrapData(r);
      return Boolean(data && typeof data.raw_yaml === 'string' && data.raw_yaml.length > 0);
    },
  });

  sleep(0.2);
}
