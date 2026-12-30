import { DefaultArtifactClient } from '@actions/artifact';
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import { dir, file, guard, input, outputs, read, sleep, upToDate, warn } from './common.js';

/** Steps come from the API with a delay, so wait until it knows that this post step has started. */
async function fetchJob(id) {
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
		if (upToDate(job.steps ?? [], Number(process.env.STATE_started))) break;
	}
	return job;
}

guard(async () => {
	const { STATE_agent: agent, STATE_pid: pid } = process.env;
	if (!agent || !pid) return; // it never started, and main has said why

	execFileSync('sudo', ['-n', 'kill', '-TERM', pid]);
	for (let i = 0; i < 150 && !fs.existsSync(file('recording.json')); i++) await sleep(100);
	if (!fs.existsSync(file('recording.json')))
		throw new Error(`the agent wrote no recording. ${read('agent.log').slice(0, 4000)}`);

	const id = input('job-id');
	const args = ['report', '-in', file('recording.json'), '-job-id', id, '-self', process.env.GITHUB_ACTION];
	try {
		const { name, steps } = await fetchJob(id);
		fs.writeFileSync(file('job.json'), JSON.stringify({ name, steps }));
		args.push('-steps', file('job.json'));
	} catch (e) {
		warn(`Steps are shown by ID, because their names couldn't be read: ${e.message}. Private repositories need the "actions: read" permission.`);
	}

	// If one output fails, the others still get the profile.
	const { summary, html, artifact, otlp } = outputs();
	const report = (extra, env = process.env) => execFileSync(agent, [...args, ...extra], { env, stdio: ['ignore', 'ignore', 'pipe'] });
	const reason = (e) => e.stderr?.toString().trim() || e.message;
	if (summary) {
		try {
			report(['-md', file('summary.md')]);
			fs.appendFileSync(process.env.GITHUB_STEP_SUMMARY, read('summary.md'));
		} catch (e) {
			warn(`The job summary couldn't be written: ${reason(e)}`);
		}
	}
	if (html) {
		try {
			const page = file(`ci-profile-${id}.html`);
			report(['-html', page]);
			await new DefaultArtifactClient().uploadArtifact(path.basename(page), [page], dir, { skipArchive: true });
		} catch (e) {
			warn(`The web page couldn't be uploaded: ${reason(e)}`);
		}
	}
	if (artifact) {
		try {
			report(['-json', file('report.json')]);
			await new DefaultArtifactClient().uploadArtifact(`ci-profile-${id}`, [file('report.json')], dir);
		} catch (e) {
			warn(`The report couldn't be uploaded: ${reason(e)}`);
		}
	}
	if (otlp) {
		try {
			report(['-send'], otlp);
			console.log('Sent the profile to the OpenTelemetry backend.');
		} catch (e) {
			warn(`The profile wasn't sent completely to the OpenTelemetry backend: ${reason(e)}`);
		}
	}
});
