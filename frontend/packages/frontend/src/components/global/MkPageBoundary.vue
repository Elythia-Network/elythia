<!--
SPDX-FileCopyrightText: Elythia-Network
SPDX-License-Identifier: AGPL-3.0-only
-->

<template>
<Suspense :timeout="0">
	<MkError v-if="failed" @retry="failed = false"/>
	<component :is="component" v-else :key="pageKey" v-bind="componentProps"/>

	<template #fallback>
		<MkLoading/>
	</template>
</Suspense>
</template>

<script lang="ts" setup>
// setup() を待つ部品を描き、失敗したらエラーと再試行のボタンを出す。再試行は部品を作り直す。
//
// ページを切り替えるときは、この部品に key を付けずに pageKey を渡す。Suspense ごと捨てると、外側の Suspense が
// 読み込み中のときに前のページの onUnmounted が先送りされ、そのまま別のページへ移ると呼ばれない
import { ref, watch } from 'vue';
import type { Component } from 'vue';
import { onSetupFailure } from '@/utility/setup-failure.js';

const props = withDefaults(defineProps<{
	component: Component;
	componentProps?: Record<string, unknown>;
	pageKey?: string;
}>(), {
	componentProps: () => ({}),
	pageKey: undefined,
});

const failed = ref(false);

onSetupFailure(() => { failed.value = true; });

watch(() => props.pageKey, () => { failed.value = false; });
</script>
