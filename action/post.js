import { DefaultArtifactClient } from '@actions/artifact';
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import { dir, file, guard, input, read, sleep, warn } from './common.js';

/** Steps come from the API with a short delay, so wait until the finished ones show as finished. */
async function fetchJob(id) {
	const url = `${process.env.GITHUB_API_URL}/repos/${process.env.GITHUB_REPOSITORY}/actions/jobs/${id}`;
	let job;
	for (let i = 0; i < 6; i++) {
		if (i) await sleep(1000);
		const res = await fetch(url, {
			headers: { Authorization: `Bearer ${input('token')}`, Accept: 'application/vnd.github+json' },
			signal: AbortSignal.timeout(10_000)
		});
		if (!res.ok) throw new Error(`HTTP ${res.status}`);
		job = await res.json();
		const steps = job.steps ?? [];
		const current = steps.findLastIndex((s) => s.status === 'in_progress');
		if (current > 0 && steps.slice(0, current).every((s) => s.status === 'completed')) break;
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
	const args = ['report', '-in', file('recording.json'), '-job-id', id, '-self', process.env.GITHUB_ACTION, '-md', file('summary.md'), '-json', file('report.json')];
	try {
		const { name, steps } = await fetchJob(id);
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
});
