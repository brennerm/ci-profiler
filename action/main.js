import { spawn } from 'node:child_process';
import { createHash } from 'node:crypto';
import fs from 'node:fs';
import { dir, file, guard, input, outputs, read, sleep } from './common.js';
import release from './release.json';

async function getAgent() {
	if (input('agent-path')) return fs.realpathSync(input('agent-path'));
	const arch = { x64: 'amd64', arm64: 'arm64' }[process.arch];
	if (!arch) throw new Error(`unsupported architecture ${process.arch}`);
	if (!release.version) throw new Error('this version of the action has no released agent');
	const url = `https://github.com/brennerm/ci-profiler/releases/download/${release.version}/agent-linux-${arch}`;
	const res = await fetch(url, { signal: AbortSignal.timeout(30_000) });
	if (!res.ok) throw new Error(`downloading the agent failed with HTTP ${res.status}`);
	const body = Buffer.from(await res.arrayBuffer());
	const sum = createHash('sha256').update(body).digest('hex');
	if (sum !== release.sha256[arch]) throw new Error(`the agent's checksum is wrong: ${sum}`);
	fs.writeFileSync(file('agent'), body, { mode: 0o755 });
	return file('agent');
}

guard(async () => {
	const started = Date.now() - process.uptime() * 1000;
	if (process.platform !== 'linux') throw new Error('only Linux runners are supported');
	const { summary, artifact, otlp } = outputs();
	const places = [summary && 'the job summary', artifact && 'an artifact', otlp && 'OpenTelemetry'].filter(Boolean);
	fs.mkdirSync(dir, { recursive: true });
	const agent = await getAgent();
	fs.chmodSync(agent, 0o755);

	const log = fs.openSync(file('agent.log'), 'w');
	const child = spawn(
		'sudo',
		['-n', agent, 'record', '-out', file('recording.json'), '-ready', file('ready'), '-interval', input('sample-interval') || '100ms'],
		{ detached: true, stdio: ['ignore', log, log] }
	);
	let exited = false;
	child.on('error', () => (exited = true));
	child.on('exit', () => (exited = true));
	child.unref();
	for (let i = 0; i < 100 && !exited; i++) {
		if (fs.existsSync(file('ready'))) {
			fs.appendFileSync(process.env.GITHUB_STATE, `agent=${agent}\npid=${read('ready')}\nstarted=${started}\n`);
			console.log(`Recording. At the end of the job, the profile goes to ${places.join(' and ')}.`);
			return;
		}
		await sleep(100);
	}
	throw new Error(`the agent didn't start. ${read('agent.log').slice(0, 4000)}`);
});
