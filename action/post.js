import { DefaultArtifactClient } from '@actions/artifact';
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import { dir, file, guard, input, otlpEnv, read, sleep, upToDate, warn } from './common.js';

/** Steps come from the API with a delay, so wait until it knows that this post step has started. */
async function fetchJob(id, since) {
	const url = `${process.env.GITHUB_API_URL}/repos/${process.env.GITHUB_REPOSITORY}/actions/jobs/${id}`;
	let job;
	for (let i = 0; i < 10; i++) {
		if (i) await sleep(1000);
		const res = await fetch(url, {
			headers: { Authorization: `Bearer ${input('token')}`, Accept: 'application/vnd.github+json' },
			signal: AbortSignal.timeout(10_000)
		});
		if (!res.ok) throw new Error(`HTTP ${res.status}`);
		job = await res.json();
		if (upToDate(job.steps ?? [], since)) break;
	}
	return job;
}

guard(async () => {
	const since = Date.now() - process.uptime() * 1000;
	const { STATE_agent: agent, STATE_pid: pid } = process.env;
	if (!agent || !pid) return; // it never started, and main has said why

	execFileSync('sudo', ['-n', 'kill', '-TERM', pid]);
	for (let i = 0; i < 150 && !fs.existsSync(file('recording.json')); i++) await sleep(100);
	if (!fs.existsSync(file('recording.json')))
		throw new Error(`the agent wrote no recording. ${read('agent.log').slice(0, 4000)}`);

	const id = input('job-id');
	const args = ['report', '-in', file('recording.json'), '-job-id', id, '-self', process.env.GITHUB_ACTION, '-md', file('summary.md'), '-json', file('report.json')];
	try {
		const { name, steps } = await fetchJob(id, since);
		fs.writeFileSync(file('job.json'), JSON.stringify({ name, steps }));
		args.push('-steps', file('job.json'));
	} catch (e) {
		warn(`Steps are shown by ID, because their names couldn't be read: ${e.message}. Private repositories need the "actions: read" permission.`);
	}
	execFileSync(agent, args, { stdio: 'inherit' });
	fs.appendFileSync(process.env.GITHUB_STEP_SUMMARY, read('summary.md'));

	try {
		await new DefaultArtifactClient().uploadArtifact(`ci-profile-${id}`, [file('report.json')], dir);
	} catch (e) {
		warn(`The report couldn't be uploaded: ${e.message}`);
	}

	const env = otlpEnv();
	if (!env) return;
	try {
		execFileSync(agent, ['export', '-in', file('report.json')], { env, stdio: ['ignore', 'inherit', 'pipe'] });
		console.log('Sent the profile to the OpenTelemetry backend.');
	} catch (e) {
		warn(`The profile wasn't sent completely to the OpenTelemetry backend: ${e.stderr?.toString().trim() || e.message}`);
	}
});
