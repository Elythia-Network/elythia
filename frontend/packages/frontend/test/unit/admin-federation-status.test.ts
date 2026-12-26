/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { afterEach, expect, test, vi } from 'vitest';
import { cleanup, render } from '@testing-library/vue';

vi.mock('@/utility/misskey-api.js', () => ({ misskeyApi: vi.fn(async () => []) }));
vi.mock('@/components/MkPagination.vue', () => ({
	default: {
		setup: () => ({ items: [
			{ id: '1', host: 'software.example', suspensionState: 'softwareSuspended' },
			{ id: '2', host: 'alive.example', suspensionState: 'none' },
		] }),
		template: '<div><slot :items="items"/></div>',
	},
}));

import AdminFederation from '@/pages/admin/federation.vue';

afterEach(cleanup);

test('an instance suspended by its software is not shown as alive', () => {
	const view = render(AdminFederation, {
		global: {
			directives: { tooltip: (el: HTMLElement, binding) => { el.dataset.tooltip = binding.value; } },
			stubs: {
				PageWithHeader: { template: '<div><slot/></div>' }, MkA: { template: '<a><slot/></a>' },
				MkPluginSlot: true, MkInput: true, MkSelect: true, FormSplit: true, MkInstanceCardMini: true,
			},
		},
	});
	const tooltips = [...view.container.querySelectorAll<HTMLElement>('[data-tooltip]')].map(el => el.dataset.tooltip);
	expect(tooltips).toEqual(['Status: Suspended (Software)', 'Status: Alive']);
});
