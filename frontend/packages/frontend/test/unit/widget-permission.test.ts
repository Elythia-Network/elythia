/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { cleanup, render } from '@testing-library/vue';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';

const state = vi.hoisted(() => ({ moderator: false }));
vi.mock('@/i.js', async (original) => ({
	...await original<typeof import('@/i.js')>(),
	get iAmModerator() { return state.moderator; },
}));

import MkWidgets from '@/components/MkWidgets.vue';

// サーバーとジョブキューの統計のストリームは、モデレーターだけが購読できる (#4612)
describe('MkWidgets', () => {
	const widgets = ['serverMetric', 'jobQueue', 'clock'].map(name => ({ name, id: name, data: {} }));
	const shown = () => {
		const view = render(MkWidgets, {
			props: { widgets, edit: false },
			global: { stubs: {
				MkInfo: true,
				...Object.fromEntries(widgets.map(w => [`widget-${w.name}`, { template: `<i class="w">${w.name}</i>` }])),
			} },
		});
		return Array.from(view.container.querySelectorAll('.w')).map(el => el.textContent);
	};

	beforeEach(() => {
		state.moderator = false;
	});

	afterEach(cleanup);

	test('hides the moderator widgets from other users', () => {
		expect(shown()).toEqual(['clock']);
	});

	test('shows them to a moderator', () => {
		state.moderator = true;
		expect(shown()).toEqual(['serverMetric', 'jobQueue', 'clock']);
	});
});
