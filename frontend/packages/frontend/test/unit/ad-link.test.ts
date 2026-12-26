/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { afterEach, describe, expect, test } from 'vitest';
import { cleanup, render } from '@testing-library/vue';
import { url as local } from '@@/js/config.js';
import MkAd from '@/components/global/MkAd.vue';

const MkA = { props: ['to'], template: '<a :data-to="to"><slot/></a>' };

function linkOf(url: string): HTMLAnchorElement | null {
	const { container } = render(MkAd, {
		props: { specify: { id: 'a', url, place: 'square', ratio: 1, imageUrl: 'https://remote.example/a.png', dayOfWeek: 0 } },
		global: { components: { MkA } },
	});
	return container.querySelector('a');
}

describe('MkAd', () => {
	afterEach(() => cleanup());

	test('opens a URL of this server inside the page', () => {
		expect(linkOf(`${local}/about`)?.dataset.to).toBe('/about');
	});

	test.each(['/about', 'https://remote.example/x', `${local}.remote.example/x`, `${local}//remote.example/x`])('uses %s as an ordinary link', (url) => {
		const a = linkOf(url);
		expect(a?.dataset.to).toBeUndefined();
		expect(a?.getAttribute('href')).toBe(url);
	});
});
