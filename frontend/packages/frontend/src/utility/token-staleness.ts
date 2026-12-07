/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

/** Days without use after which an access token is marked in the installed apps page (#3065). */
export const STALE_TOKEN_DAYS = 90;

const DAY_MS = 24 * 60 * 60 * 1000;

/**
 * Whether a token has not been used for STALE_TOKEN_DAYS or more. A token
 * without lastUsedAt is judged by createdAt; with neither, it is not marked.
 */
export function isStaleToken(lastUsedAt: string | null | undefined, createdAt: string | null | undefined, now: number = Date.now()): boolean {
	const at = Date.parse(lastUsedAt ?? createdAt ?? '');
	if (Number.isNaN(at)) return false;
	return now - at >= STALE_TOKEN_DAYS * DAY_MS;
}
