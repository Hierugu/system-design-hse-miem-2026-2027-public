// Один заранее купленный билет на итерацию. Подготовка: tools/prepare-v4.py.
import http from 'k6/http';
import exec from 'k6/execution';
import { check } from 'k6';
import { SharedArray } from 'k6/data';
import { Counter, Rate, Trend } from 'k6/metrics';
import { BASE_URL } from './lib.js';

const rate = Number(__ENV.V4_RATE || 10);
const seconds = Number(__ENV.V4_SECONDS || 120);
const count = rate * seconds;
const price = Number(__ENV.V4_PRICE_MINOR || 450000);
const fixtures = new SharedArray('resale tickets', () => JSON.parse(open(__ENV.V4_FIXTURES || './results/v4-fixtures.json')));
if (fixtures.length < count) throw new Error(`Нужно ${count} разных билетов, подготовлено ${fixtures.length}`);

const started = new Counter('v4_started');
const completed = new Counter('v4_completed');
const serverErrors = new Rate('v4_5xx');
const endToEnd = new Trend('v4_end_to_end', true);
const thresholds = {
  v4_started: [`count==${count}`], v4_completed: [`count==${count}`],
  http_reqs: [`count==${4 * count}`], dropped_iterations: ['count==0'],
  v4_5xx: ['rate<0.001'], checks: ['rate==1'],
};
for (const [step, budget] of Object.entries({ list: 300, reserve: 300, pay: 2000, tickets: 300 })) {
  thresholds[`http_req_duration{name:${step}}`] = [`p(95)<=${budget}`];
}
export const options = {
  scenarios: { resale: { executor: 'constant-arrival-rate', rate, timeUnit: '1s',
    duration: `${seconds}s`, preAllocatedVUs: 32, maxVUs: 64, gracefulStop: '20s' } },
  thresholds, summaryTrendStats: ['avg', 'p(50)', 'p(95)', 'p(99)', 'max'],
  systemTags: ['status', 'method', 'name', 'scenario', 'expected_response', 'check'],
};

function request(step, method, path, body, expected) {
  const r = http.request(method, BASE_URL + path, body ? JSON.stringify(body) : null, {
    headers: { 'Content-Type': 'application/json' }, tags: { name: step },
    responseCallback: http.expectedStatuses(expected),
  });
  serverErrors.add(r.status >= 500 && r.status < 600);
  return check(r, { [`${step}: HTTP ${expected}`]: x => x.status === expected }) ? r : null;
}

export default function () {
  const index = exec.scenario.iterationInTest;
  // На правой границе окна k6 может вызвать ещё одну итерацию.
  if (index >= count) return;
  const f = fixtures[index];
  const listing = `/v1/tickets/${f.ticket}/listings/${f.listing}`;
  const start = Date.now();
  started.add(1);
  if (!request('list', 'PUT', listing, { user_id: f.owner, price_minor: price }, 204)) return;
  const reserve = request('reserve', 'POST', listing + '/reserve', { user_id: f.buyer }, 200);
  if (!reserve || !check(reserve, { 'резерв создан': r => !!r.json('reservation_id') })) return;
  const pay = request('pay', 'PUT', listing + '/payments/' + reserve.json('reservation_id'), { user_id: f.buyer }, 200);
  if (!pay || !check(pay, { 'передача завершена': r => r.json('status') === 'completed' && !!r.json('ticket_id') })) return;
  const result = request('tickets', 'GET', `/v1/users/${f.buyer}/tickets`, null, 200);
  if (!result || !check(result, { 'покупатель получил своё место с новым билетом': r => {
    const ts = r.json('tickets');
    return ts.length === 1 && ts[0].id === pay.json('ticket_id') && ts[0].id !== f.ticket && ts[0].seat_id === f.seat;
  } })) return;
  completed.add(1);
  endToEnd.add(Date.now() - start);
}
