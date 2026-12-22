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
