import assert from 'node:assert';
import test from 'node:test';
import { otlpEnv, outputs, upToDate } from './common.js';

const step = (name, status, from, to) => ({
	name,
	status,
	started_at: from && `2026-12-23T10:00:${from}Z`,
	completed_at: to && `2026-12-23T10:00:${to}Z`
});
const started = Date.parse('2026-12-23T10:00:11.400Z');
const before = [step('Set up job', 'completed', '08', '10'), step('Run profiler', 'completed', '11', '12'), step('Run checkout', 'completed', '12', '29')];

test("accepts the list once the profiler's post step runs in it", () => {
	const done = [...before, step('Run true', 'completed', '30', '30'), step('Post Run checkout', 'completed', '30', '30')];
	assert(upToDate([...done, step('Post Run profiler', 'in_progress', '30'), step('Complete job', 'pending')], started));
});
test('waits while an earlier step still shows as running, even one from the same second', () => {
	assert(!upToDate([...before, step('Run true', 'in_progress', '30')], started));
	assert(!upToDate([...before, step('Run true', 'completed', '30', '30'), step('Post Run checkout', 'in_progress', '30')], started));
});
test('waits while an earlier step is unfinished or none is running', () => {
	assert(!upToDate([...before, step('Run true', 'in_progress', '30'), step('Post Run profiler', 'in_progress', '30')], started));
	assert(!upToDate([...before, step('Post Run profiler', 'pending')], started));
	assert(!upToDate([], started));
});
test("sends nothing without an endpoint, even if the job has one for its own programs", () => {
	assert.strictEqual(otlpEnv({ OTEL_EXPORTER_OTLP_ENDPOINT: 'http://job' }), undefined);
});
test('turns each output on by itself', () => {
	const names = ['SUMMARY', 'HTML', 'ARTIFACT', 'OTLP-ENDPOINT'];
	const on = (...values) => {
		names.forEach((n, i) => (process.env[`INPUT_${n}`] = values[i]));
		try {
			return Object.values(outputs()).map(Boolean);
		} finally {
			names.forEach((n) => delete process.env[`INPUT_${n}`]);
		}
	};
	assert.deepStrictEqual(on('true', 'false', 'false', ''), [true, false, false, false]);
	assert.deepStrictEqual(on('False', 'True', '', ''), [false, true, false, false]);
	assert.deepStrictEqual(on('false', 'false', 'true', 'http://backend'), [false, false, true, true]);
	assert.deepStrictEqual(on('true', 'true', 'true', 'http://backend'), [true, true, true, true]);
	assert.throws(() => on('false', 'false', 'false', ''), /no output/);
	assert.throws(() => on('true', 'true', 'yes', ''), /"artifact" must be/);
});
test('passes on only the inputs', () => {
	process.env['INPUT_OTLP-TRACES-ENDPOINT'] = 'https://backend/v1/traces';
	process.env['INPUT_OTLP-HEADERS'] = 'a=b';
	const env = otlpEnv({ PATH: '/bin', OTEL_EXPORTER_OTLP_ENDPOINT: 'http://job', OTEL_EXPORTER_OTLP_TRACES_HEADERS: 'job=1' });
	assert.deepStrictEqual(env, { PATH: '/bin', OTEL_EXPORTER_OTLP_TRACES_ENDPOINT: 'https://backend/v1/traces', OTEL_EXPORTER_OTLP_HEADERS: 'a=b' });
});
