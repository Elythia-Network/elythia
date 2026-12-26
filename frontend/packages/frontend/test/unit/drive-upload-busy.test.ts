/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { alert } from '@/os.js';
import { i18n } from '@/i18n.js';
import { uploadFile } from '@/utility/drive.js';
import { CHUNK_RETRY_DELAYS } from '@/utility/drive-chunk-retry.js';
import { loadImage, uploadGameImage } from '@/utility/upload-game-image.js';

const { capability, policies } = vi.hoisted(() => ({
	capability: { enabled: true },
	policies: { maxFileSizeMb: 100, canUseChunkedUpload: true as boolean | undefined },
}));

vi.mock('@/os.js', () => ({ alert: vi.fn() }));
vi.mock('@/stream.js', () => ({ useStream: vi.fn() }));
vi.mock('@/preferences.js', () => ({ prefer: { s: {} } }));
vi.mock('@/i.js', () => ({ $i: { token: 'token', policies } }));
vi.mock('@/instance.js', () => ({
	instance: {
		maxFileSize: 100 * 1024 * 1024,
		get chunkedUpload() { return capability.enabled ? { chunkSize: 4 } : null; },
		get features() { return { chunkedUpload: capability.enabled }; },
	},
}));

const NGINX_503 = '<html><head><title>503 Service Temporarily Unavailable</title></head></html>';
const stored = { id: 'file' };

/** Responses the fake XMLHttpRequest gives, in order. status 0 is a transport failure. */
let replies: { status: number; body: string }[] = [];
let sent: { url: string; index: FormDataEntryValue | null }[] = [];
let calls: string[] = [];
let finish: () => Promise<Response>;

class FakeXHR {
	status = 0;
	response: string | null = null;
	upload: { onprogress?: (ev: unknown) => void } = {};
	onload: ((ev: unknown) => void) | null = null;
	onerror: (() => void) | null = null;
	onabort: (() => void) | null = null;
	private url = '';
	private progress = 1;
	open(_method: string, url: string): void { this.url = url; }
	abort(): void { this.onabort?.(); }
	send(body: FormData): void {
		sent.push({ url: this.url, index: body.get('index') });
		// 最後の片は、本文の区切りの分だけ大きい値を伝える。
		if (body.get('index') === '1') this.progress = 6;
		const reply = replies.shift();
		if (reply == null) throw new Error('unexpected request');
		if (reply.status < 0) return; // 応答を待っている状態
		queueMicrotask(() => {
			this.upload.onprogress?.({ lengthComputable: true, loaded: reply.status === 200 ? this.progress : 3 });
			if (reply.status === 0) return this.onerror?.();
			this.status = reply.status;
			this.response = reply.body;
			this.onload?.({ target: this });
		});
	}
}

const ok = { status: 200, body: JSON.stringify(stored) };
const busy = { status: 503, body: NGINX_503 };
const lost = { status: 0, body: '' };
const pending = { status: -1, body: '' };
const apiError = (status: number, error: object): { status: number; body: string } => ({ status, body: JSON.stringify({ error }) });

beforeEach(() => {
	vi.useFakeTimers();
	capability.enabled = true;
	policies.canUseChunkedUpload = true;
	replies = [];
	sent = [];
	calls = [];
	finish = async () => Response.json(stored);
	vi.stubGlobal('XMLHttpRequest', FakeXHR);
	vi.spyOn(window, 'fetch').mockImplementation(async input => {
		const endpoint = String(input).replace(/^.*\/create-chunked\//, '');
		calls.push(endpoint);
		switch (endpoint) {
			case 'start': return Response.json({ uploadId: 'up', chunkSize: 4, totalChunks: 2 });
			case 'finish': return await finish();
			case 'abort': return new Response(null, { status: 204 });
			default: throw new Error(`unexpected request: ${endpoint}`);
		}
	});
});

afterEach(() => {
	vi.useRealTimers();
	vi.unstubAllGlobals();
	vi.restoreAllMocks();
	vi.mocked(alert).mockClear();
});

/** Uploads two chunks and resolves to the outcome after all timers ran. */
async function upload(): Promise<unknown> {
	const outcome = uploadFile(new Blob(['12345678'])).filePromise.then(f => f, () => 'rejected');
	await vi.runAllTimersAsync();
	return await outcome;
}

const alerts = (): unknown[] => vi.mocked(alert).mock.calls.map(([props]) => (props as { text?: string }).text);

describe('chunked upload', () => {
	test('resends a chunk refused with 503 or lost on the way', async () => {
		replies = [ok, busy, lost, ok];
		expect(await upload()).toEqual(stored);
		expect(sent.map(s => s.index)).toEqual(['0', '1', '1', '1']);
		expect(calls).toEqual(['start', 'finish']);
		expect(alert).not.toHaveBeenCalled();
	});

	test('waits before each resend', async () => {
		replies = [busy, ok, ok];
		const outcome = uploadFile(new Blob(['12345678'])).filePromise;
		await vi.advanceTimersByTimeAsync(CHUNK_RETRY_DELAYS[0] - 1);
		expect(sent).toHaveLength(1);
		await vi.advanceTimersByTimeAsync(1);
		expect(sent).toHaveLength(3);
		await outcome;
	});

	test('gives up after the last resend, tells the server is busy once, and discards the session', async () => {
		replies = Array.from({ length: CHUNK_RETRY_DELAYS.length + 1 }, () => busy);
		expect(await upload()).toBe('rejected');
		expect(replies).toHaveLength(0);
		expect(alerts()).toEqual([i18n.ts._elythiaUpload.busy]);
		expect(calls).toEqual(['start', 'abort']);
	});

	test('does not resend a chunk refused for another reason', async () => {
		replies = [apiError(404, { code: 'NO_SUCH_UPLOAD_SESSION' })];
		expect(await upload()).toBe('rejected');
		expect(sent).toHaveLength(1);
		expect(alerts()).toEqual([i18n.ts._chunkedUpload.sessionExpired]);
		expect(calls).toEqual(['start', 'abort']);
	});

	test('goes on when the lost attempt had stored the chunk', async () => {
		const conflict = (expected: number): { status: number; body: string } => apiError(409, { code: 'INVALID_CHUNK_INDEX', info: { expected } });
		replies = [lost, conflict(1), ok];
		expect(await upload()).toEqual(stored);

		// 誤って先へ進めば成功するよう、次の片の応答も置いておく。
		replies = [lost, conflict(0), ok];
		expect(await upload()).toBe('rejected');
		replies = [conflict(1), ok];
		expect(await upload()).toBe('rejected');
	});

	test('waits for an earlier attempt that the server is still storing', async () => {
		replies = [lost, apiError(409, { code: 'UPLOAD_SESSION_BUSY' }), ok, ok];
		expect(await upload()).toEqual(stored);
	});

	test('never moves the progress back', async () => {
		replies = [busy, ok, ok];
		const loaded: number[] = [];
		const outcome = uploadFile(new Blob(['12345678']), { onProgress: p => loaded.push(p.loaded) }).filePromise;
		await vi.runAllTimersAsync();
		await outcome;
		expect(loaded).toEqual([3, 3, 4, 8, 8]);
	});

	test.each([
		['the answer is lost', async () => { throw new TypeError('network'); }],
		['a reverse proxy answers', async () => new Response(NGINX_503, { status: 504 })],
		['another request is finishing it', async () => Response.json({ error: { code: 'UPLOAD_SESSION_BUSY' } }, { status: 409 })],
	])('keeps the session after finish when %s, even if it is cancelled later', async (_name, res) => {
		replies = [ok, ok];
		finish = res;
		const { filePromise, abort } = uploadFile(new Blob(['12345678']));
		await expect(filePromise).rejects.toBeDefined();
		abort();
		expect(calls).toEqual(['start', 'finish']);
		expect(alert).toHaveBeenCalledTimes(1);
	});

	test('discards the session when the server refuses finish', async () => {
		replies = [ok, ok];
		finish = async () => Response.json({ error: { code: 'INTERNAL_ERROR' } }, { status: 500 });
		expect(await upload()).toBe('rejected');
		expect(calls).toEqual(['start', 'finish', 'abort']);
		expect(alert).toHaveBeenCalledTimes(1);
	});

	test('discards the session once when cancelled while starting or sending', async () => {
		const starting = uploadFile(new Blob(['12345678']));
		starting.abort();
		await expect(starting.filePromise).rejects.toBeDefined();
		await vi.runAllTimersAsync();
		expect(calls).toEqual(['start', 'abort']);

		calls = [];
		replies = [pending];
		const sending = uploadFile(new Blob(['12345678']));
		const outcome = sending.filePromise.catch(() => 'rejected');
		await vi.advanceTimersByTimeAsync(10);
		sending.abort();
		await vi.runAllTimersAsync();
		expect(await outcome).toBe('rejected');
		expect(calls).toEqual(['start', 'abort']);
		expect(alert).not.toHaveBeenCalled();
	});

	test('stops waiting when the user cancels', async () => {
		replies = [busy];
		const { filePromise, abort } = uploadFile(new Blob(['12345678']));
		const outcome = filePromise.catch(() => 'rejected');
		await vi.advanceTimersByTimeAsync(10);
		abort();
		await vi.runAllTimersAsync();
		expect(await outcome).toBe('rejected');
		expect(sent).toHaveLength(1);
		expect(calls).toEqual(['start', 'abort']);
		expect(alert).not.toHaveBeenCalled();
	});
});

describe('single upload', () => {
	// 分割のセッションは必ず断られるので、上限の内なら従来経路で上げられるようにする
	test('is used when the role does not allow chunked uploads', async () => {
		policies.canUseChunkedUpload = false;
		replies = [ok];
		expect(await upload()).toEqual(stored);
		expect(sent.map(x => x.url)).toEqual([expect.stringContaining('drive/files/create')]);
		expect(sent[0].index).toBeNull();
	});

	test('is not forced when the server does not tell the policy', async () => {
		policies.canUseChunkedUpload = undefined;
		replies = [ok, ok];
		expect(await upload()).toEqual(stored);
		expect(sent.map(x => x.index)).toEqual(['0', '1']);
	});

	test.each([
		[503, () => i18n.ts._elythiaUpload.busy],
		[502, () => `${i18n.ts.somethingHappened} (502)`],
	])('does not show the page of the reverse proxy (%i)', async (status, text) => {
		capability.enabled = false;
		replies = [{ status, body: NGINX_503 }];
		expect(await upload()).toBe('rejected');
		expect(alerts()).toEqual([text()]);
	});
});

describe('uploadGameImage', () => {
	const run = (res: () => Promise<Response>): Promise<unknown> => {
		vi.mocked(window.fetch).mockImplementation(res);
		return uploadGameImage(new Blob(['x']), 'token', null).catch(err => ({ err }));
	};

	test('resolves to the file, or rejects with a message', async () => {
		expect(await run(async () => Response.json(stored))).toEqual(stored);
		expect(await run(async () => new Response(NGINX_503, { status: 503 }))).toEqual({ err: i18n.ts._elythiaUpload.busy });
		expect(await run(async () => Response.json({ error: {} }, { status: 400 }))).toEqual({ err: i18n.ts.somethingHappened });
		expect(await run(async () => { throw new TypeError('network'); })).toEqual({ err: i18n.ts.somethingHappened });
	});
});

describe('loadImage', () => {
	test.each([['load', 'loaded'], ['error', 'failed']])('settles on %s', async (event, expected) => {
		vi.stubGlobal('Image', class extends EventTarget {
			set src(_url: string) { queueMicrotask(() => this.dispatchEvent(new Event(event))); }
		});
		expect(await loadImage('/logo.png').then(() => 'loaded', () => 'failed')).toBe(expected);
	});
});
