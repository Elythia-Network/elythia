/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

/**
 * Whether the notes of this author are shown in cat speech (nyaize).
 *
 * A cat (`isCat`) speaks as a cat unless it turned that off with `speakAsCat:
 * false` (#4499). The server sends `speakAsCat` only when it is false, and
 * older servers never send it, so a missing value keeps upstream's behavior.
 */
export function speaksAsCat(author: { isCat?: boolean; speakAsCat?: boolean } | null | undefined): boolean {
	return author?.isCat === true && author.speakAsCat !== false;
}
