import http from 'k6/http';
import { check } from 'k6';
import { Rate, Trend } from 'k6/metrics';

const BASE_URL = (__ENV.BASE_URL || 'http://127.0.0.1:8080').replace(/\/$/, '');
const API_KEY = __ENV.API_KEY;
const RUN_ID = __ENV.RUN_ID || 'manual-run';
const RUN_PHASE = __ENV.RUN_PHASE || 'measure';
const RATE = positiveInteger('JOURNEYS_PER_SEC', 20);
const DURATION = positiveInteger(RUN_PHASE === 'warmup' ? 'WARMUP_SECONDS' : 'HOLD_SECONDS', RUN_PHASE === 'warmup' ? 30 : 60);
const PAYER = __ENV.PAYER_ADDRESS || '0x1111111111111111111111111111111111111111';
const RECIPIENT = __ENV.RECIPIENT_ADDRESS || '0x2222222222222222222222222222222222222222';
const AMOUNT_WEI = __ENV.AMOUNT_WEI || '1000000000000000';
const RESULTS_DIR = __ENV.RESULTS_DIR || `results/${RUN_ID}`;

if (!API_KEY || API_KEY.length < 32) throw new Error('API_KEY must be configured and contain at least 32 characters');
if (!['warmup', 'measure'].includes(RUN_PHASE)) throw new Error('RUN_PHASE must be warmup or measure');
if (!/^[A-Za-z0-9._-]+$/.test(RUN_ID)) throw new Error('RUN_ID may contain only letters, digits, dot, underscore, and hyphen');
if (!/^0x[\da-fA-F]{40}$/.test(PAYER) || !/^0x[\da-fA-F]{40}$/.test(RECIPIENT)) {
  throw new Error('PAYER_ADDRESS and RECIPIENT_ADDRESS must be EVM addresses');
}
if (!/^[1-9]\d{0,77}$/.test(AMOUNT_WEI)) throw new Error('AMOUNT_WEI must be a positive base-10 integer');

const journeySuccess = new Rate('journey_success');
const journeyDuration = new Trend('journey_duration', true);
const operationMetrics = {
  create: operationMetric('request_01_create_intent'),
  replay: operationMetric('request_02_idempotent_replay'),
  read: operationMetric('request_03_read_intent'),
};

export const options = {
  scenarios: {
    payment_intent: {
      executor: 'constant-arrival-rate',
      rate: RATE,
      timeUnit: '1s',
      duration: `${DURATION}s`,
      preAllocatedVUs: positiveInteger('K6_PRE_ALLOCATED_VUS', Math.max(1, Math.ceil(RATE * 2))),
      exec: 'paymentJourney',
      tags: { phase: RUN_PHASE },
    },
  },
  systemTags: ['method', 'name', 'status', 'scenario', 'expected_response', 'error', 'error_code', 'proto', 'check', 'group'],
  summaryTrendStats: ['avg', 'min', 'med', 'max', 'p(90)', 'p(95)', 'p(99)'],
  summaryTimeUnit: 'ms',
  thresholds: {
    http_req_failed: ['rate<=0.001'],
    journey_success: ['rate>=0.999'],
    journey_duration: ['p(95)<=500', 'p(99)<=1000'],
    dropped_iterations: ['count==0'],
  },
};

export function paymentJourney() {
  const started = Date.now();
  const key = `${RUN_ID}-${__VU}-${__ITER}-${started}`;
  const params = {
    headers: { 'Content-Type': 'application/json', 'Authorization': `Bearer ${API_KEY}`, 'Idempotency-Key': key },
    tags: { phase: RUN_PHASE },
    timeout: '10s',
  };
  const body = JSON.stringify({ payerAddress: PAYER, recipientAddress: RECIPIENT, amountWei: AMOUNT_WEI });
  let succeeded = false;
  let paymentID;

  try {
    const created = http.post(`${BASE_URL}/v1/payments`, body, { ...params, tags: { ...params.tags, name: 'POST /v1/payments' } });
    const createdBody = jsonOrNull(created);
    paymentID = createdBody?.id;
    const createOK = check(created, {
      'intent created': (response) => response.status === 201,
      'intent has UUID': () => typeof paymentID === 'string' && paymentID.length > 0,
      'intent is pending': () => createdBody?.status === 'pending',
      'amount is returned unchanged': () => createdBody?.amountWei === AMOUNT_WEI,
    });
    recordOperation(operationMetrics.create, created, createOK);
    if (!createOK) return;

    const replay = http.post(`${BASE_URL}/v1/payments`, body, { ...params, tags: { ...params.tags, name: 'POST /v1/payments idempotent replay' } });
    const replayBody = jsonOrNull(replay);
    const replayOK = check(replay, {
      'idempotent replay returns success': (response) => response.status === 201,
      'idempotent replay is marked': (response) => response.headers['Idempotent-Replayed']?.[0] === 'true',
      'idempotent replay returns same payment': () => replayBody?.id === paymentID,
    });
    recordOperation(operationMetrics.replay, replay, replayOK);
    if (!replayOK) return;

    const read = http.get(`${BASE_URL}/v1/payments/${paymentID}`, {
      headers: { 'Authorization': `Bearer ${API_KEY}` },
      tags: { phase: RUN_PHASE, name: 'GET /v1/payments/{id}' },
      timeout: '10s',
    });
    const readBody = jsonOrNull(read);
    succeeded = check(read, {
      'payment read succeeds': (response) => response.status === 200,
      'payment ID matches': () => readBody?.id === paymentID,
      'payment remains pending before chain submission': () => readBody?.status === 'pending',
    });
    recordOperation(operationMetrics.read, read, succeeded);
  } finally {
    journeySuccess.add(succeeded, { phase: RUN_PHASE });
    journeyDuration.add(Date.now() - started, { phase: RUN_PHASE });
  }
}

export function handleSummary(data) {
  const metadata = {
    run_id: RUN_ID,
    phase: RUN_PHASE,
    scenario: 'payment_intent_idempotency_and_read',
    rate_journeys_per_second: RATE,
    duration_seconds: DURATION,
    chain_submission_included: false,
    payment_asset: 'configured EVM native asset; amount expressed in smallest unit',
    load_generator: 'k6 2.4.0 expected; record actual `k6 version` with the run',
  };
  return {
    [`${RESULTS_DIR}/summary.json`]: JSON.stringify(data, null, 2),
    [`${RESULTS_DIR}/run-metadata.json`]: JSON.stringify(metadata, null, 2),
  };
}

function jsonOrNull(response) {
  try { return response.json(); } catch (_) { return null; }
}

function positiveInteger(name, fallback) {
  const raw = __ENV[name];
  const value = raw === undefined || raw === '' ? fallback : Number(raw);
  if (!Number.isInteger(value) || value <= 0) throw new Error(`${name} must be a positive integer`);
  return value;
}

function operationMetric(name) {
  return { duration: new Trend(`${name}_duration`, true), success: new Rate(`${name}_success`) };
}

function recordOperation(metric, response, success) {
  metric.duration.add(response.timings.duration, { phase: RUN_PHASE });
  metric.success.add(success, { phase: RUN_PHASE });
}
