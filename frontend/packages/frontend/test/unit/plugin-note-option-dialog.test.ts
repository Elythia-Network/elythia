/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

// プラグインの指定のダイアログが、編集中の値の説明をクリアの横に出すこと (#4405)。

import { afterEach, describe, expect, test } from 'vitest';
import { cleanup, fireEvent, render } from '@testing-library/vue';
import { defineComponent, h, nextTick } from 'vue';
import MkPluginNoteOptionDialog from '@/components/MkPluginNoteOptionDialog.vue';

afterEach(() => {
	cleanup();
});

// 編集用の部品の代わり。押すたびに値の数を1つ増やす。
const Editor = defineComponent({
	props: { modelValue: { type: null, required: false } },
	emits: ['update:modelValue'],
	setup(props, { emit }) {
		return () => h('button', { 'data-testid': 'bump', onClick: () => emit('update:modelValue', { n: ((props.modelValue as { n?: number } | null)?.n ?? 0) + 1 }) }, 'bump');
	},
});

// 本物の枠は背景のクリックで閉じるので、属性 (onClick) を受け取らない形にする。
const ModalStub = defineComponent({
	inheritAttrs: false,
	setup(_, { slots, expose }) {
		expose({ close: () => {} });
		return () => h('div', [slots.header?.(), slots.default?.()]);
	},
});

function mount(footer?: (value: unknown) => string | null, initialValue: unknown = null) {
	return render(MkPluginNoteOptionDialog, {
		props: { title: 'Targets', component: Editor, initialValue, footer },
		global: { stubs: { MkModalWindow: ModalStub } },
	});
}

describe('MkPluginNoteOptionDialog footer', () => {
	test('shows the text about the value being edited next to the clear button, and follows edits', async () => {
		const view = mount(v => v == null ? null : `count ${(v as { n: number }).n}`, { n: 2 });
		expect(view.getByTestId('plugin-note-option-footer').textContent).toBe('count 2');
		await fireEvent.click(view.getByTestId('bump'));
		await nextTick();
		expect(view.getByTestId('plugin-note-option-footer').textContent).toBe('count 3');
	});

	test('shows nothing without a footer or when it returns null', () => {
		expect(mount().queryByTestId('plugin-note-option-footer')).toBeNull();
		cleanup();
		expect(mount(() => null).queryByTestId('plugin-note-option-footer')).toBeNull();
	});
});
