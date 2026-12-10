/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { describe, expect, it } from 'vitest';
import { avatarDecorationStyle } from '@/utility/avatar-decoration-style.js';

describe('avatarDecorationStyle', () => {
	it('sets nothing for the default placement', () => {
		expect(avatarDecorationStyle({})).toEqual({ rotate: undefined, scale: undefined, translate: undefined, opacity: undefined });
		expect(avatarDecorationStyle({ angle: 0, flipH: false, offsetX: 0, offsetY: 0, scale: 1, opacity: 1 }))
			.toEqual({ rotate: undefined, scale: undefined, translate: undefined, opacity: undefined });
	});

	it('turns a stored angle (a fraction of a turn) into degrees', () => {
		expect(avatarDecorationStyle({ angle: 0.25 }).rotate).toBe('90deg');
	});

	// The anchor is the avatar box while the image is twice its size, so a
	// stored offset (in image units) doubles when expressed in box percent.
	it('expresses offsets in percent of the avatar box', () => {
		expect(avatarDecorationStyle({ offsetX: 0.1, offsetY: -0.25 }).translate).toBe('20% -50%');
	});

	it('flips horizontally through a negative x scale', () => {
		expect(avatarDecorationStyle({ flipH: true }).scale).toBe('-1 1');
		expect(avatarDecorationStyle({ flipH: true, scale: 1.5 }).scale).toBe('-1.5 1.5');
		expect(avatarDecorationStyle({ scale: 0.5 }).scale).toBe('0.5 0.5');
	});

	it('passes the opacity through', () => {
		expect(avatarDecorationStyle({ opacity: 0.4 }).opacity).toBe(0.4);
	});
});
