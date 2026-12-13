<!--
SPDX-FileCopyrightText: Elythia-Network
SPDX-License-Identifier: AGPL-3.0-only
-->

<!--
	Elythia: 連合の失敗の記録への入り口 (#4421 / 親 #4418)。

	利用者の管理画面とサーバーの情報の画面に置き、その相手との失敗に絞った
	「連合のエラー」(/admin/federation-errors) を開く。Elythia 独自の
	admin/federation/errors/summary (モデレーター以上) で直近の回数を数え、
	失敗が無ければ何も出さない。置く側がモデレーター以上のときだけ置く。

	相手 (actor) で数えるのは受信と鍵の取得だけ。送信の記録は相手の actor を持たず
	(配送のジョブは宛先の inbox しか持たない)、受信も 1 分に 20 組を超えた分はホストだけの
	行にまとまるので、リモートの利用者の画面にはホストで数える入り口も並べる。こちらの利用者
	(userId) で数えるときも、そのまとまった受信の行は数えない。
	件数には、署名を確かめる前の受信 (相手の申告) の行も入る。
-->

<template>
<FormLink v-if="failed || (summary !== null && summary.failures > 0)" :to="to" data-testid="federation-errors-link" :data-scope="scope">
	<template #icon><i class="ti ti-alert-triangle"></i></template>
	{{ label }}
	<template #suffix>
		<span v-if="summary !== null" data-testid="federation-errors-link-count">{{ i18n.tsx._federationErrors.entryCount({ days: summary.retentionDays, n: number(summary.failures) }) }}</span>
		<!-- 数えられなくても、失敗が無いとは言えないので入り口は出す -->
		<span v-else data-testid="federation-errors-link-unavailable">{{ i18n.ts._federationErrors.entryUnavailable }}</span>
	</template>
</FormLink>
<!-- 数え終えて 0 回だったことの印 (何も描かない。spec が読み込みの終わりを待つため) -->
<span v-else-if="summary !== null" data-testid="federation-errors-link-none" :data-scope="scope" hidden></span>
</template>

<script lang="ts" setup>
import { computed, ref } from 'vue';
import type * as Elythia from 'elythia-js';
import FormLink from '@/components/form/link.vue';
import { misskeyApi } from '@/utility/misskey-api.js';
import { i18n } from '@/i18n.js';
import number from '@/filters/number.js';

// 絞り込みは 1 つだけ渡す。actor は `@user@host` で渡す (router.definition.ts の
// federation-errors の注記。`%` を含む URI は query で元に戻らない)。
const props = defineProps<{
	host?: string;
	actor?: string;
	userId?: string;
}>();

const summary = ref<Elythia.FederationErrorsSummary | null>(null);
const failed = ref(false);

const filters = computed(() => {
	const f: { host?: string; actor?: string; userId?: string } = {};
	if (props.host) f.host = props.host;
	if (props.actor) f.actor = props.actor;
	if (props.userId) f.userId = props.userId;
	return f;
});

// 何で絞るか。ラベルで、何を数えたかを分ける。
const scope = computed(() => props.actor ? 'actor' : props.userId ? 'user' : 'host');

const label = computed(() => {
	switch (scope.value) {
		case 'actor': return i18n.ts._federationErrors.entryActor;
		case 'user': return i18n.ts._federationErrors.entryUser;
		default: return i18n.tsx._federationErrors.entryHost({ host: props.host ?? '' });
	}
});

const to = computed(() => `/admin/federation-errors?${new URLSearchParams(filters.value).toString()}`);

async function load(): Promise<void> {
	try {
		summary.value = await misskeyApi('admin/federation/errors/summary', filters.value);
	} catch {
		failed.value = true;
	}
}

load();
</script>
