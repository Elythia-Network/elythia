<!--
SPDX-FileCopyrightText: Elythia-Network
SPDX-License-Identifier: AGPL-3.0-only
-->

<!--
サーバープラグインが登録したノートのヘッダーのバッジ (#4405)。ローカル限定の
アイコンの隣に置く。登録が無ければ何も描かない。
-->
<template>
<template v-for="badge in badges" :key="badge.plugin">
	<span style="margin-left: 0.5em;" :data-plugin-note-badge="badge.plugin"><component :is="badge.component" :note="badgeNote"/></span>
</template>
</template>

<script lang="ts" setup>
import { computed, onErrorCaptured } from 'vue';
import type * as Elythia from 'elythia-js';
import { noteHeaderBadges, toBadgeNote } from '@/plugin-api.js';

const props = defineProps<{
	note: Elythia.entities.Note;
}>();

const badges = computed(() => noteHeaderBadges());
const badgeNote = computed(() => toBadgeNote(props.note));

// プラグインのバッジの不具合で、ノートの描画を止めない。
onErrorCaptured((err) => {
	if (_DEV_) console.warn('[plugin:note-badge] badge failed', err);
	return false;
});
</script>
