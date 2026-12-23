import assert from 'node:assert';
import test from 'node:test';
import { upToDate } from './common.js';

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
