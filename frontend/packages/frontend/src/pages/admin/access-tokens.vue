<!--
SPDX-FileCopyrightText: Elythia-Network
SPDX-License-Identifier: AGPL-3.0-only
-->

<!--
	Elythia: アクセストークンの棚卸し (#3065)。純正 backend にはこの endpoint が無い。
	管理者だけが開ける (誰が管理の権限を持つトークンを持っているかを出すので)。
-->
<template>
<PageWithHeader>
	<div class="_spacer" style="--MI_SPACER-w: 900px; --MI_SPACER-min: 16px; --MI_SPACER-max: 32px;">
		<div class="_gaps_m">
			<div :class="$style.caption">{{ i18n.ts._accessTokens.description }}</div>
			<div class="_buttons">
				<MkButton :disabled="busy" data-testid="access-tokens-reload" @click="load"><i class="ti ti-refresh"></i> {{ i18n.ts._accessTokens.reload }}</MkButton>
			</div>
			<MkInfo>{{ i18n.ts._accessTokens.lastUsedNote }}</MkInfo>
			<!-- 再読み込みに失敗しても、読み込み済みの表は残して警告を重ねる -->
			<MkInfo v-if="error !== null" warn data-testid="access-tokens-error">{{ i18n.ts._accessTokens.unavailable }} {{ error }}</MkInfo>
			<MkLoading v-if="apps === null && (error === null || busy)"/>
			<template v-if="apps !== null">
				<MkFolder :defaultOpen="true" data-testid="access-tokens-apps">
					<template #label>{{ i18n.ts._accessTokens.apps }}</template>
					<template #suffix>{{ i18n.tsx._accessTokens.totals({ groups: number(apps.totalGroups), tokens: number(apps.totalTokens) }) }}</template>
					<div class="_gaps_s">
						<div :class="$style.caption">{{ i18n.ts._accessTokens.appsCaption }}</div>
						<div v-if="apps.groups.length === 0" :class="$style.caption">{{ i18n.ts._accessTokens.noTokens }}</div>
						<div v-else :class="$style.tableWrap">
							<table :class="$style.table">
								<thead>
									<tr>
										<th>{{ i18n.ts._accessTokens.columnApp }}</th>
										<th>{{ i18n.ts._accessTokens.columnTokens }}</th>
										<th>{{ i18n.ts._accessTokens.columnUsers }}</th>
										<th>{{ i18n.ts._accessTokens.columnLastUsed }}</th>
									</tr>
								</thead>
								<tbody>
									<tr v-for="(g, i) in apps.groups" :key="i" data-testid="access-tokens-app-row">
										<td :class="$style.name">
											<i v-if="g.appId !== null" class="ti ti-apps" :class="$style.sub"></i>
											{{ g.name ?? i18n.ts._accessTokens.noName }}
										</td>
										<td>{{ number(g.tokens) }}</td>
										<td>{{ number(g.users) }}</td>
										<td>
											<MkTime v-if="g.lastUsedAt !== null" :time="g.lastUsedAt"/>
											<span v-else :class="$style.sub">{{ i18n.ts._accessTokens.neverUsed }}</span>
										</td>
									</tr>
								</tbody>
							</table>
						</div>
					</div>
				</MkFolder>

				<MkFolder :defaultOpen="true" data-testid="access-tokens-admin-scoped">
					<template #label>{{ i18n.ts._accessTokens.adminScoped }}</template>
					<div class="_gaps_s">
						<div :class="$style.caption">{{ i18n.ts._accessTokens.adminScopedCaption }}</div>
						<div v-if="scoped.length === 0" :class="$style.caption">{{ i18n.ts._accessTokens.noAdminScoped }}</div>
						<div v-for="t in scoped" :key="t.id" :class="$style.token" data-testid="access-tokens-admin-scoped-row">
							<div :class="$style.tokenHead">
								<MkA :to="`/admin/user/${t.userId}`" :class="$style.user">
									<MkAvatar v-if="t.user" :user="t.user" :class="$style.avatar"/>
									<i v-else class="ti ti-user-off"></i>
									<MkAcct v-if="t.user" :user="t.user"/>
									<span v-else>{{ i18n.ts._accessTokens.missingUser }}</span>
								</MkA>
								<span :class="$style.name">{{ t.name ?? i18n.ts._accessTokens.noName }}</span>
							</div>
							<div :class="$style.sub">
								{{ i18n.ts._accessTokens.columnLastUsed }}:
								<MkTime v-if="t.lastUsedAt !== null" :time="t.lastUsedAt"/>
								<template v-else>{{ i18n.ts._accessTokens.neverUsed }}</template>
							</div>
							<div :class="$style.perms">
								<span v-for="p in t.adminPermission" :key="p" class="_monospace" :class="$style.perm">{{ p }}</span>
							</div>
						</div>
						<MkInfo v-if="moreError !== null" warn data-testid="access-tokens-load-more-error">{{ i18n.ts._accessTokens.unavailable }} {{ moreError }}</MkInfo>
						<MkButton v-if="hasMore" :disabled="busy" data-testid="access-tokens-load-more" @click="loadMore">{{ i18n.ts._accessTokens.loadMore }}</MkButton>
					</div>
				</MkFolder>
			</template>
		</div>
	</div>
</PageWithHeader>
</template>

<script lang="ts" setup>
import { ref } from 'vue';
import type * as Elythia from 'elythia-js';
import MkButton from '@/components/MkButton.vue';
import MkFolder from '@/components/MkFolder.vue';
import MkInfo from '@/components/MkInfo.vue';
import { misskeyApi } from '@/utility/misskey-api.js';
import { i18n } from '@/i18n.js';
import { definePage } from '@/page.js';
import number from '@/filters/number.js';

const PAGE_SIZE = 30;

const apps = ref<Elythia.AccessTokenAppSummary | null>(null);
const scoped = ref<Elythia.AdminScopedAccessToken[]>([]);
const hasMore = ref(false);
// 取得できなかったときのサーバーのエラーの文言。空の表を出すと「トークンが無い」と読めてしまう。
const error = ref<string | null>(null);
// 続きを引けなかったときの文言。読み込み済みの一覧は消さずに残す。
const moreError = ref<string | null>(null);
const busy = ref(false);

function errorMessage(err: unknown): string {
	return (err as { message?: string } | null)?.message ?? String(err);
}

async function load(): Promise<void> {
	busy.value = true;
	try {
		const [summary, first] = await Promise.all([
			misskeyApi('admin/access-tokens/apps', {}),
			misskeyApi('admin/access-tokens/admin-scoped', { limit: PAGE_SIZE }),
		]);
		apps.value = summary;
		scoped.value = first;
		hasMore.value = first.length === PAGE_SIZE;
		error.value = null;
		moreError.value = null;
	} catch (err) {
		error.value = errorMessage(err);
	} finally {
		busy.value = false;
	}
}

async function loadMore(): Promise<void> {
	const last = scoped.value.at(-1);
	if (last === undefined) return;
	busy.value = true;
	try {
		const next = await misskeyApi('admin/access-tokens/admin-scoped', { limit: PAGE_SIZE, untilId: last.id });
		scoped.value = [...scoped.value, ...next];
		hasMore.value = next.length === PAGE_SIZE;
		moreError.value = null;
	} catch (err) {
		moreError.value = errorMessage(err);
	} finally {
		busy.value = false;
	}
}

load();

definePage(() => ({
	title: i18n.ts._accessTokens.title,
	icon: 'ti ti-key',
}));
</script>

<style lang="scss" module>
.caption {
	font-size: 0.9em;
	opacity: 0.8;
}

.sub {
	font-size: 0.9em;
	opacity: 0.7;
}

.name {
	font-weight: bold;
	word-break: break-all;
}

.tableWrap {
	overflow-x: auto;
}

.table {
	width: 100%;
	border-collapse: collapse;

	th, td {
		padding: 4px 8px;
		text-align: left;
		vertical-align: top;
		border-bottom: solid 0.5px var(--MI_THEME-divider);
	}
}

.token {
	padding: 8px 0;
	border-bottom: solid 0.5px var(--MI_THEME-divider);
}

.tokenHead {
	display: flex;
	flex-wrap: wrap;
	gap: 4px 12px;
	align-items: center;
}

.user {
	display: inline-flex;
	gap: 6px;
	align-items: center;
}

.avatar {
	width: 24px;
	height: 24px;
}

.perms {
	display: flex;
	flex-wrap: wrap;
	gap: 4px;
	margin-top: 4px;
}

.perm {
	font-size: 0.85em;
	padding: 1px 6px;
	border-radius: 4px;
	background: var(--MI_THEME-buttonBg);
}
</style>
