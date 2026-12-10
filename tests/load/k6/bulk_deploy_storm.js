import http from 'k6/http';
import { check, fail, sleep } from 'k6';
import { Rate, Trend } from 'k6/metrics';
import {
  authHeaders,
  baseUrl,
  idempotencyHeaders,
  parseJson,
  parseTargetAgentIds,
  unwrapData,
} from './lib/config.js';

const convergenceTrend = new Trend('deployment_convergence_ms', true);
const convergedRate = new Rate('deployment_converged');

const timeoutSec = __ENV.CONVERGENCE_TIMEOUT_SEC
  ? Number(__ENV.CONVERGENCE_TIMEOUT_SEC)
  : 30;

export const options = {
  vus: 1,
  iterations: 1,
  thresholds: {
    http_req_failed: ['rate<0.01'],
    deployment_converged: ['rate==1'],
    deployment_convergence_ms: [`max<${timeoutSec * 1000}`],
  },
};

function discoverActiveAgentIds() {
  const explicit = parseTargetAgentIds();
  if (explicit.length > 0) {
    return explicit;
  }

  const ids = [];
  let cursor = null;
  for (let page = 0; page < 10; page++) {
    const qs = cursor
      ? `limit=50&trust_status=ACTIVE&cursor=${encodeURIComponent(cursor)}`
      : 'limit=50&trust_status=ACTIVE';
    const res = http.get(`${baseUrl()}/api/v1/fleet/agents?${qs}`, {
      headers: authHeaders(),
    });
    if (res.status !== 200) {
      fail(`failed to discover active agents: HTTP ${res.status}`);
    }
    const body = parseJson(res);
    const items = body && Array.isArray(body.data) ? body.data : [];
    for (const item of items) {
      if (item && item.agent_id) {
        ids.push(item.agent_id);
      }
    }
    const next =
      (body && body.meta && body.meta.pagination && body.meta.pagination.next_cursor) ||
      (body && body.pagination && body.pagination.next_cursor) ||
      null;
    if (!next) {
      break;
    }
    cursor = next;
  }
  return ids;
}

export default function () {
  const revisionId = (__ENV.REVISION_ID || '').trim();
  if (!revisionId) {
    fail('REVISION_ID environment variable is required');
  }

  const targetAgentIds = discoverActiveAgentIds();
  if (targetAgentIds.length === 0) {
    fail('no target agents found; set TARGET_AGENT_IDS or start fleet-sim');
  }

  const startedAt = Date.now();
  const createRes = http.post(
    `${baseUrl()}/api/v1/fleet/deployments`,
    JSON.stringify({
      revision_id: revisionId,
      target_agent_ids: targetAgentIds,
      force_override: __ENV.FORCE_OVERRIDE !== 'false',
    }),
    { headers: idempotencyHeaders() },
  );

  check(createRes, {
    'deployment accepted (202)': (r) => r.status === 202,
  });
  if (createRes.status !== 202) {
    convergedRate.add(0);
    fail(`POST /api/v1/fleet/deployments failed with ${createRes.status}: ${createRes.body}`);
  }

  const created = unwrapData(createRes);
  const deploymentId = created && created.deployment_id;
  if (!deploymentId) {
    convergedRate.add(0);
    fail('deployment response missing deployment_id');
  }

  const deadline = startedAt + timeoutSec * 1000;
  let converged = false;
  let lastSummary = null;

  while (Date.now() <= deadline) {
    const pollRes = http.get(
      `${baseUrl()}/api/v1/fleet/deployments/${encodeURIComponent(deploymentId)}`,
      { headers: authHeaders() },
    );
    check(pollRes, {
      'deployment poll status 200': (r) => r.status === 200,
    });

    const view = unwrapData(pollRes);
    const summary = view && view.summary;
    if (summary) {
      lastSummary = summary;
      const pendingOrRunning =
        Number(summary.in_progress || 0) + Number(summary.pending_offline || 0);
      const total = Number(summary.total || 0);
      const effective = Number(summary.effective || 0);
      const failed = Number(summary.failed || 0);
      const skipped = Number(summary.skipped || 0);

      if (total > 0 && pendingOrRunning === 0 && effective + failed + skipped >= total) {
        converged = failed === 0 && effective > 0;
        break;
      }
    }
    sleep(1);
  }

  const elapsedMs = Date.now() - startedAt;
  convergenceTrend.add(elapsedMs);
  convergedRate.add(converged ? 1 : 0);

  check(lastSummary, {
    'all targets converged to EFFECTIVE': () => converged,
  });
}
