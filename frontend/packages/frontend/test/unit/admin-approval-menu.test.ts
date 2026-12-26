/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { afterEach, expect, test, vi } from 'vitest';
import { cleanup, render, waitFor } from '@testing-library/vue';
import { defineComponent, h, nextTick, Suspense } from 'vue';
import { instance } from '@/instance.js';

vi.mock('search-index:admin', () => ({ searchIndexes: [] }));
vi.mock('@/utility/misskey-api.js', () => ({ misskeyApi: vi.fn(async (endpoint: string) => endpoint === 'admin/meta' ? {} : []) }));
vi.mock('@/utility/admin-setting-warnings.js', async (original) => ({
	...await original<object>(),
	loadDismissedWarnings: async () => [],
}));
vi.mock('@/router.js', async () => {
	const { ref } = await import('vue');
	return { useRouter: () => ({ currentRef: ref({ route: { path: '/admin' }, child: undefined }), replace: () => {} }) };
});
vi.mock('@/components/MkSuperMenu.vue', () => ({
	default: { props: ['def'], template: '<nav><template v-for="group in def"><i v-for="item in group.items" :data-to="item.to"/></template></nav>' },
}));

import AdminIndex from '@/pages/admin/index.vue';

afterEach(cleanup);

// 設定を変えると instance が書き換わる。読み直さなくても、メニューに反映する
test('the menu follows the approval setting without a reload', async () => {
	instance.approvalRequiredForSignup = false;
	const view = render(defineComponent({ render: () => h('div', [h(Suspense, null, { default: () => h(AdminIndex) })]) }), {
		global: { stubs: { MkInfo: true, MkA: true, NestedRouterView: true } },
	});
	const item = () => view.container.querySelector('[data-to="/admin/signup-applications"]');
	await waitFor(() => expect(view.container.querySelector('[data-to="/admin/users"]')).not.toBeNull());
	expect(item()).toBeNull();
	instance.approvalRequiredForSignup = true;
	await nextTick();
	expect(item()).not.toBeNull();
	instance.approvalRequiredForSignup = false;
	await nextTick();
	expect(item()).toBeNull();
});
