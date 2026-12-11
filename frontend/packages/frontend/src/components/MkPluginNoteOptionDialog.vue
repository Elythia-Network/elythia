<!--
SPDX-FileCopyrightText: Elythia-Network
SPDX-License-Identifier: AGPL-3.0-only
-->

<template>
<MkModalWindow
	ref="dialog"
	:width="450"
	:withOkButton="true"
	@click="cancel()"
	@ok="ok()"
	@close="cancel()"
	@closed="emit('closed')"
>
	<template #header>{{ title }}</template>

	<div class="_spacer _gaps" style="--MI_SPACER-min: 20px; --MI_SPACER-max: 32px;">
		<component :is="component" v-model="value"/>
		<div :class="$style.footer">
			<MkButton danger data-testid="plugin-note-option-clear" @click="clear()"><i class="ti ti-x"></i> {{ i18n.ts.clear }}</MkButton>
			<span v-if="footerText != null" :class="$style.footerText" data-testid="plugin-note-option-footer">{{ footerText }}</span>
		</div>
	</div>
</MkModalWindow>
</template>

<script lang="ts" setup>
import { computed, ref, useTemplateRef } from 'vue';
import type { Component } from 'vue';
import MkModalWindow from '@/components/MkModalWindow.vue';
import MkButton from '@/components/MkButton.vue';
import { i18n } from '@/i18n.js';

const props = defineProps<{
	title: string;
	component: Component;
	initialValue: unknown;
	/** The option's text about the value being edited (#4405)。クリアの横に2行まで出す。 */
	footer?: (value: unknown) => string | null;
}>();

const emit = defineEmits<{
	(ev: 'done', v: { canceled: true } | { canceled: false; value: unknown }): void;
	(ev: 'closed'): void;
}>();

const dialog = useTemplateRef('dialog');

// 編集中の値は写しに持つ。取り消したときに、フォームの値を書き換えないため。
// 値はAPIへJSONで送るものなので、JSONで写す。
const value = ref<unknown>(props.initialValue == null ? null : JSON.parse(JSON.stringify(props.initialValue)));

const footerText = computed(() => props.footer?.(value.value) ?? null);

let settled = false;

function settle(result: { canceled: true } | { canceled: false; value: unknown }) {
	if (settled) return;
	settled = true;
	emit('done', result);
	dialog.value?.close();
}

function ok() {
	settle({ canceled: false, value: value.value });
}

function clear() {
	settle({ canceled: false, value: null });
}

function cancel() {
	settle({ canceled: true });
}
</script>

<style lang="scss" module>
.footer {
	display: flex;
	align-items: center;
	gap: 12px;
}

// 2行に固定する。説明の長さで、ダイアログの中身の高さが変わらないように。
.footerText {
	min-width: 0;
	font-size: 0.85em;
	line-height: 1.4;
	height: 2.8em;
	display: -webkit-box;
	-webkit-box-orient: vertical;
	-webkit-line-clamp: 2;
	overflow: hidden;
	white-space: pre-line;
	overflow-wrap: anywhere;
	opacity: 0.8;
}
</style>
