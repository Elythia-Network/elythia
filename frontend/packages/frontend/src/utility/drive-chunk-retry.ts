/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

/** Delays before each resend of a chunk, in milliseconds. */
export const CHUNK_RETRY_DELAYS = [1000, 2000, 4000, 8000];

/** A request of the chunked upload that failed. status is 0 when no response arrived. */
export class UploadRejectedError extends Error {
	constructor(public readonly status: number, public readonly body: string | null) {
		super(`upload request rejected: ${status}`);
	}
}

/**
 * Whether a resent chunk was refused because an earlier attempt had stored it.
 *
 * 前の送信の応答だけが届かず、送り直しと重なると、サーバーは「次は index + 1」と答える。
 * その片は届いているので、成功として先へ進む。
 */
export function isChunkAlreadyStored(status: number, body: string | null, index: number): boolean {
	if (status !== 409) return false;
	const error = parseApiError(body);
	return error?.code === 'INVALID_CHUNK_INDEX' && error.info?.expected === index + 1;
}

/**
 * Whether the server itself refused the request and is no longer working on it.
 *
 * finish を送った後に、破棄してよいかの判断に使う。応答が無いときと、手前のプロキシが答えた
 * ときは、サーバーが結合を続けていることがあり、破棄するとできかけのファイルを壊す。
 */
export function isDefiniteRefusal(err: unknown): boolean {
	if (!(err instanceof UploadRejectedError)) return false;
	const code = parseApiError(err.body)?.code;
	return code != null && code !== 'UPLOAD_SESSION_BUSY';
}

function parseApiError(body: string | null): { code?: string; info?: { expected?: number } } | null {
	try {
		return JSON.parse(body ?? '')?.error ?? null;
	} catch {
		return null;
	}
}

// UPLOAD_SESSION_BUSY は、応答だけを失った前の送信を、サーバーがまだ処理しているとき。
function isRetryable(err: unknown): boolean {
	return err instanceof UploadRejectedError &&
		(err.status === 503 || err.status === 0 || parseApiError(err.body)?.code === 'UPLOAD_SESSION_BUSY');
}

/**
 * Calls send until it succeeds, waiting between attempts. Only a busy server or
 * session and a missing response are retried; the last error is thrown as is.
 */
export async function retryChunk(send: (attempt: number) => Promise<void>, signal: AbortSignal): Promise<void> {
	for (let attempt = 0; ; attempt++) {
		try {
			await send(attempt);
			return;
		} catch (err) {
			if (!isRetryable(err) || signal.aborted || attempt >= CHUNK_RETRY_DELAYS.length) throw err;
			await wait(CHUNK_RETRY_DELAYS[attempt], signal);
			if (signal.aborted) throw err;
		}
	}
}

function wait(ms: number, signal: AbortSignal): Promise<void> {
	return new Promise(resolve => {
		const done = (): void => {
			window.clearTimeout(timer);
			signal.removeEventListener('abort', done);
			resolve();
		};
		const timer = window.setTimeout(done, ms);
		signal.addEventListener('abort', done, { once: true });
	});
}
