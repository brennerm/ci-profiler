import fs from 'node:fs';
import path from 'node:path';

export const input = (name) => (process.env[`INPUT_${name.toUpperCase()}`] ?? '').trim();
export const dir = path.join(process.env.RUNNER_TEMP ?? '/tmp', 'ci-profiler');
export const file = (name) => path.join(dir, name);
export const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

const escape = (s) => String(s).replace(/%/g, '%25').replace(/\r/g, '%0D').replace(/\n/g, '%0A');
export const warn = (msg) => console.log(`::warning title=CI profiler::${escape(msg)}`);
export const read = (name) => (fs.existsSync(file(name)) ? fs.readFileSync(file(name), 'utf8') : '');

/** Runs fn. The profiler must never fail the user's job, so errors become warnings. */
export async function guard(fn) {
	try {
		await fn();
	} catch (e) {
		warn(`No profile for this job: ${e?.message ?? e}`);
	}
	process.exit(0);
}

/**
 * The agent's environment for sending the profile, or nothing if no endpoint is set. The job's own
 * OTEL_EXPORTER_OTLP_* variables are for the programs it runs, so they don't count.
 */
export function otlpEnv(env = process.env) {
	const set = ['endpoint', 'traces-endpoint', 'metrics-endpoint', 'headers'].map((n) => [n, input(`otlp-${n}`)]).filter(([, v]) => v);
	if (!set.some(([n]) => n.endsWith('endpoint'))) return;
	return {
		...Object.fromEntries(Object.entries(env).filter(([k]) => !k.startsWith('OTEL_EXPORTER_OTLP_'))),
		...Object.fromEntries(set.map(([n, v]) => [`OTEL_EXPORTER_OTLP_${n.toUpperCase().replace('-', '_')}`, v]))
	};
}

/** Where the profile goes. Each output is on only if its input says so. */
export function outputs() {
	const on = (name) => {
		const value = input(name).toLowerCase();
		if (!['true', 'false', ''].includes(value)) throw new Error(`"${name}" must be true or false`);
		return value === 'true';
	};
	const res = { summary: on('summary'), html: on('html'), artifact: on('artifact'), otlp: otlpEnv() };
	if (!Object.values(res).some(Boolean)) throw new Error('no output is on: set "summary", "html", "artifact" or "otlp-endpoint"');
	return res;
}

/**
 * Whether the API's steps are current: the one that runs is the profiler's post step. While the API is
 * behind, it's an earlier one. `started` is when the profiler's main step ran, in ms. The API truncates
 * times to seconds, so they can't tell apart short steps at the end of the job, but the names can.
 */
export function upToDate(steps, started) {
	const current = steps.findLastIndex((s) => s.status === 'in_progress');
	const ran = steps.filter((s) => Date.parse(s.started_at) <= started && !(Date.parse(s.completed_at) < Math.floor(started / 1000) * 1000));
	return (
		current > 0 &&
		ran.some((s) => steps[current].name === `Post ${s.name}`) &&
		steps.slice(0, current).every((s) => s.status === 'completed')
	);
}
