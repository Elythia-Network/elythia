/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { afterEach, describe, expect, test, vi } from 'vitest';
import { cleanup, render } from '@testing-library/vue';
import { defineComponent, h } from 'vue';
import XMessage from '@/pages/chat/XMessage.vue';
import MkMfm from '@/components/global/MkMfm.js';

vi.mock('@/i.js', () => ({ $i: null, iAmModerator: false, iAmAdmin: false, ensureSignin: () => ({ id: 'me', policies: { chatAvailability: 'available' } }) }));
// このサーバーには blob という絵文字がある
vi.mock('@/custom-emojis.js', () => ({ hasCustomEmoji: (name: string) => name === 'blob', customEmojis: { value: [] }, customEmojisMap: new Map() }));
vi.mock('@/components/global/MkCustomEmoji.vue', () => ({
	default: { props: ['name', 'host'], template: '<i data-testid="emoji">{{ name }}@{{ host }}</i>' },
}));
vi.mock('@/components/MkUrlPreview.vue', () => ({ default: { props: ['url'], template: '<i data-testid="preview">{{ url }}</i>' } }));

function mount(host: string | null, text: string) {
	const stub = defineComponent({ setup: (_, { slots }) => () => h('div', slots.default?.()) });
	return render(XMessage, {
		props: {
			message: {
				id: 'm', createdAt: new Date(0).toISOString(), fromUserId: 'you', text, reactions: [],
				fromUser: { id: 'you', username: 'you', host, emojis: {} },
			} as never,
		},
		global: {
			components: { Mfm: MkMfm as never },
			stubs: { MkAvatar: true, MkUserName: true, MkTime: true, MkA: true, MkFukidashi: stub, MkMediaList: true, MkReactionIcon: true, TransitionGroup: stub },
			directives: { tooltip: {} },
		},
	});
}

// #4638
describe('custom emoji in a chat message', () => {
	afterEach(() => cleanup());

	test('are those of the server of the sender', () => {
		expect(mount('remote.example', 'hi :blob:').getByTestId('emoji').textContent).toBe('blob@remote.example');
	});

	test('of a local sender are those of this server', () => {
		expect(mount(null, 'hi :blob:').getByTestId('emoji').textContent).toBe('blob@');
	});

	// 直後に英数字が続く絵文字は、名前があるときだけ絵文字になり、その後ろは URL になる。
	// 相手のサーバーの絵文字を、このサーバーの絵文字の有無で判断しない。
	test('decide the link previews in the same way as the text', () => {
		const text = ':blob:https://x.example/';
		for (const host of ['remote.example', null]) {
			const view = mount(host, text);
			expect(view.queryAllByTestId('preview').length).toBe(view.container.querySelectorAll('a[href="https://x.example/"]').length);
			cleanup();
		}
	});
});
