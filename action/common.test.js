import assert from 'node:assert';
import test from 'node:test';
import { otlpEnv, upToDate } from './common.js';

const step = (status, second) => ({ status, started_at: second && `2026-12-23T10:00:${second}Z` });
const since = Date.parse('2026-12-23T10:00:30.400Z');

test('accepts the list once the current step runs in it', () => {
	assert(upToDate([step('completed', '10'), step('completed', '29'), step('in_progress', '30'), step('pending')], since));
});
test('waits while an earlier step still shows as running', () => {
	assert(!upToDate([step('completed', '10'), step('in_progress', '29'), step('pending')], since));
});
test('waits while an earlier step is unfinished or none is running', () => {
	assert(!upToDate([step('completed', '10'), step('in_progress', '29'), step('in_progress', '30')], since));
	assert(!upToDate([step('completed', '10'), step('completed', '29'), step('pending')], since));
	assert(!upToDate([], since));
});
test("sends nothing without an endpoint, even if the job has one for its own programs", () => {
	assert.strictEqual(otlpEnv({ OTEL_EXPORTER_OTLP_ENDPOINT: 'http://job' }), undefined);
});
test('passes on only the inputs', () => {
	process.env['INPUT_OTLP-TRACES-ENDPOINT'] = 'https://backend/v1/traces';
	process.env['INPUT_OTLP-HEADERS'] = 'a=b';
	const env = otlpEnv({ PATH: '/bin', OTEL_EXPORTER_OTLP_ENDPOINT: 'http://job', OTEL_EXPORTER_OTLP_TRACES_HEADERS: 'job=1' });
	assert.deepStrictEqual(env, { PATH: '/bin', OTEL_EXPORTER_OTLP_TRACES_ENDPOINT: 'https://backend/v1/traces', OTEL_EXPORTER_OTLP_HEADERS: 'a=b' });
});
