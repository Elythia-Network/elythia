<!--
SPDX-FileCopyrightText: Elythia-Network
SPDX-License-Identifier: AGPL-3.0-only
-->

<!--
	Elythia: モデレーターが利用者の投稿を調べるタブ (#3424)。

	**自動では引かない。** 表示するとモデレーションログに残るので、タブを
	開いただけでは記録しない。押されたときだけ最初のページを取る。
	Paginator は本家のエンドポイントの型しか受けないので、ページ送りは自前で持つ
	(follow-requests の通知せずに受け入れたフォローと同じ)。
-->
<template>
<div class="_gaps_m">
	<MkInfo warn>{{ i18n.ts._mkgoAdminUserNotes.notice }}</MkInfo>

	<!--
		**失敗を「投稿が無い」と見せない。** 調査で取り違えるので、理由を出す。最初の
		ページで失敗したら、ボタンに戻してやり直せるようにする。
	-->
	<MkInfo v-if="error" warn data-testid="admin-user-notes-error">{{ error }}</MkInfo>

	<MkButton v-if="!started" primary data-testid="admin-user-notes-run" @click="load(true)"><i class="ti ti-eye"></i> {{ i18n.ts._mkgoAdminUserNotes.run }}</MkButton>

	<template v-else>
		<div v-if="loading && notes.length === 0" :class="$style.placeholder"><MkLoading/></div>
		<MkResult v-else-if="!loading && notes.length === 0" type="empty" :text="i18n.ts.noNotes"/>
		<div v-else class="_gaps" data-testid="admin-user-notes-list">
			<MkNote v-for="note in notes" :key="note.id" :class="$style.note" :note="note"/>
		</div>
		<MkButton v-if="hasMore" :disabled="loading" rounded style="margin: 0 auto;" @click="load(false)">{{ i18n.ts.loadMore }}</MkButton>
	</template>
</div>
</template>

<script lang="ts" setup>
import { ref } from 'vue';
import type * as Elythia from 'elythia-js';
import MkButton from '@/components/MkButton.vue';
import MkInfo from '@/components/MkInfo.vue';
import MkNote from '@/components/MkNote.vue';
import { i18n } from '@/i18n.js';
import { misskeyApi } from '@/utility/misskey-api.js';

const props = defineProps<{ userId: string }>();

// **`userId` は watch していない。** `/admin/user/:userId` は RouterView が
// full path で key するので、別の利用者へ移ると component ごと作り直される
// (admin-user.related-accounts と同じ前提)。

const PAGE_SIZE = 20;
const started = ref(false);
const loading = ref(false);
const hasMore = ref(false);
const notes = ref<Elythia.entities.Note[]>([]);
const error = ref<string | null>(null);

async function load(reset: boolean) {
	if (loading.value) return;
	started.value = true;
	loading.value = true;
	error.value = null;
	try {
		const last = reset ? undefined : notes.value.at(-1);
		// 返信・リノート・チャンネルの投稿も含めて調べる。withFiles は withReplies と
		// 同時に指定できないので送らない。
		const page = await misskeyApi('admin/show-user-notes', {
			userId: props.userId,
			limit: PAGE_SIZE,
			withReplies: true,
			withRenotes: true,
			withChannelNotes: true,
			...(last != null ? { untilId: last.id } : {}),
		});
		notes.value = reset ? page : [...notes.value, ...page];
		hasMore.value = page.length === PAGE_SIZE;
	} catch (err) {
		error.value = (err as { message?: string } | null)?.message ?? i18n.ts.somethingHappened;
		if (reset) {
			notes.value = [];
			started.value = false;
		}
	} finally {
		loading.value = false;
	}
}
</script>

<style lang="scss" module>
.placeholder {
	display: flex;
	justify-content: center;
}

.note {
	background: var(--MI_THEME-panel);
	border-radius: var(--MI-radius);
	overflow: clip;
}
</style>
