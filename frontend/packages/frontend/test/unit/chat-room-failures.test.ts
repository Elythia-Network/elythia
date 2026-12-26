/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { afterEach, beforeEach, expect, test, vi } from 'vitest';
import { cleanup, fireEvent, render, waitFor } from '@testing-library/vue';

const mocks = vi.hoisted(() => ({ misskeyApi: vi.fn(), apiWithDialog: vi.fn(), confirm: vi.fn() }));

vi.mock('@/i.js', () => ({ $i: null, iAmModerator: false, iAmAdmin: false, ensureSignin: () => ({ id: 'me', policies: { chatAvailability: 'available' } }) }));
vi.mock('@/utility/misskey-api.js', () => ({ misskeyApi: mocks.misskeyApi }));
vi.mock('@/os.js', () => ({ apiWithDialog: mocks.apiWithDialog, confirm: mocks.confirm }));
vi.mock('@/router.js', () => ({ useRouter: () => ({ push: () => {} }) }));
vi.mock('@/utility/sound.js', () => ({ playMisskeySfx: () => {} }));
vi.mock('@/stream.js', () => ({ useStream: () => ({ useChannel: () => ({ on: () => {}, send: () => {}, dispose: () => {} }) }) }));
vi.mock('@/composables/use-mutation-observer.js', () => ({ useMutationObserver: () => {} }));
vi.mock('@/components/MkButton.vue', () => ({
	default: { props: ['wait'], emits: ['click'], template: '<button :data-wait="String(wait === true)" @click="$emit(\'click\')"><slot/></button>' },
}));
for (const name of ['XMessage', 'room.form', 'room.search', 'room.members', 'room.info']) {
	vi.doMock(`@/pages/chat/${name}.vue`, () => ({ default: { template: '<div/>' } }));
}

const message = (n: number) => ({ id: `m${n}`, createdAt: new Date(1e12 - n * 1000).toISOString(), fromUserId: 'you', fromUser: { id: 'you' }, reactions: [] });
let invited: boolean;
let more: () => Promise<unknown>;

beforeEach(() => {
	invited = false;
	mocks.confirm.mockResolvedValue({ canceled: false });
	mocks.misskeyApi.mockImplementation(async (endpoint: string, params: { untilId?: string }) => {
		if (endpoint === 'chat/rooms/show') return { id: 'room', name: 'room', invitationExists: invited };
		return params.untilId == null ? Array.from({ length: 20 }, (_, i) => message(i)) : await more();
	});
});
afterEach(() => {
	cleanup();
	vi.clearAllMocks();
});

async function mount() {
	const Room = (await import('@/pages/chat/room.vue')).default;
	return render(Room, {
		props: { roomId: 'room' },
		global: {
			config: { errorHandler: () => {} },
			stubs: {
				PageWithHeader: { template: '<div><slot/><slot name="footer"/></div>' },
				MkLoading: { template: '<i data-testid="loading"/>' },
				MkResult: { props: ['type'], template: '<i data-testid="result">{{ type }}</i>' },
				MkInfo: true, TransitionGroup: { template: '<div><slot/></div>' },
			},
		},
	});
}

test.each([
	['INTERNAL_ERROR', 'error'],
	['NO_SUCH_ROOM', 'notFound'],
])('shows an error instead of loading forever when joining fails with %s', async (code, type) => {
	invited = true;
	mocks.apiWithDialog.mockRejectedValue({ code });
	const view = await mount();
	await waitFor(() => expect(view.queryByTestId('result')?.textContent).toBe(type));
	expect(view.queryByTestId('loading')).toBeNull();
});

test('the "load more" button can be pressed again after a failure', async () => {
	more = async () => { throw { code: 'INTERNAL_ERROR' }; };
	const view = await mount();
	const button = await waitFor(() => {
		const el = view.container.querySelector<HTMLElement>('button[data-wait]');
		expect(el).not.toBeNull();
		return el!;
	});
	await fireEvent.click(button);
	expect(mocks.misskeyApi).toHaveBeenLastCalledWith('chat/messages/room-timeline', expect.objectContaining({ untilId: 'm19' }));
	await waitFor(() => expect(button.dataset.wait).toBe('false'));

	more = async () => [message(20)];
	await fireEvent.click(button);
	// 30 件に満たないので、続きは無い
	await waitFor(() => expect(view.container.querySelector('button[data-wait]')).toBeNull());
});
