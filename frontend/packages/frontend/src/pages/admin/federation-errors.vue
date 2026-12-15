<!--
SPDX-FileCopyrightText: Elythia-Network
SPDX-License-Identifier: AGPL-3.0-only
-->

<!--
	Elythia: 連合の失敗の記録 (#4420 / 親 #4418)。純正 backend にはこの endpoint が無い。
	Elythia 独自の admin/federation/errors (モデレーター以上) を読み、ホスト・相手・こちらの
	利用者・向き・理由で絞り込んで新しい順に出す。
-->
<template>
<PageWithHeader>
	<div class="_spacer" style="--MI_SPACER-w: 900px; --MI_SPACER-min: 16px; --MI_SPACER-max: 32px;">
		<div class="_gaps_m">
			<div :class="$style.caption">{{ i18n.ts._federationErrors.description }}</div>

			<MkFolder :defaultOpen="true" data-testid="federation-errors-filters">
				<template #icon><i class="ti ti-filter"></i></template>
				<template #label>{{ i18n.ts._federationErrors.filters }}</template>
				<div class="_gaps_s">
					<MkInput v-model="host" type="text" :spellcheck="false" data-testid="federation-errors-host" @enter="apply">
						<template #label>{{ i18n.ts.host }}</template>
					</MkInput>
					<MkInput v-model="actor" type="text" :spellcheck="false" data-testid="federation-errors-actor" @enter="apply">
						<template #label>{{ i18n.ts._federationErrors.actor }}</template>
						<template #caption>{{ i18n.ts._federationErrors.actorCaption }}</template>
					</MkInput>
					<div>
						<div :class="$style.fieldLabel">{{ i18n.ts._federationErrors.localUser }}</div>
						<div :class="$style.userPick">
							<template v-if="userId !== ''">
								<MkA v-if="selectedUser" :to="`/admin/user/${selectedUser.id}`" :class="$style.user" data-testid="federation-errors-user">
									<MkAvatar :user="selectedUser" :class="$style.avatar"/>
									<MkAcct :user="selectedUser"/>
								</MkA>
								<span v-else class="_monospace" data-testid="federation-errors-user">{{ userId }}</span>
								<MkButton small data-testid="federation-errors-user-clear" @click="clearUser">{{ i18n.ts._federationErrors.clearUser }}</MkButton>
							</template>
							<MkButton v-else small data-testid="federation-errors-user-select" @click="selectUser"><i class="ti ti-user-search"></i> {{ i18n.ts._federationErrors.selectUser }}</MkButton>
						</div>
					</div>
					<div :class="$style.selects">
						<MkSelect v-model="direction" :items="directionDef" :class="$style.select" data-testid="federation-errors-direction">
							<template #label>{{ i18n.ts._federationErrors.direction }}</template>
						</MkSelect>
						<MkSelect v-model="reason" :items="reasonDef" :class="$style.select" data-testid="federation-errors-reason">
							<template #label>{{ i18n.ts._federationErrors.reason }}</template>
						</MkSelect>
					</div>
					<div class="_buttons">
						<MkButton primary :disabled="busy" data-testid="federation-errors-apply" @click="apply"><i class="ti ti-search"></i> {{ i18n.ts._federationErrors.apply }}</MkButton>
						<MkButton :disabled="busy" data-testid="federation-errors-clear" @click="clearFilters">{{ i18n.ts._federationErrors.clear }}</MkButton>
						<!-- 入力中の条件で引き直す (「絞り込む」と同じ。最新の記録を見たいときに押す) -->
						<MkButton :disabled="busy" data-testid="federation-errors-reload" @click="load"><i class="ti ti-refresh"></i> {{ i18n.ts._federationErrors.reload }}</MkButton>
					</div>
				</div>
			</MkFolder>

			<!-- 再読み込みに失敗しても、読み込み済みの一覧は残して警告を重ねる -->
			<MkInfo v-if="error !== null" warn data-testid="federation-errors-error">{{ error }}</MkInfo>
			<MkLoading v-if="items === null && (error === null || busy)"/>
			<template v-if="items !== null">
				<!-- 保持期間はサーバーが教える。画面で決め打ちすると、サーバーが変えたときに黙って嘘になる -->
				<MkInfo v-if="retentionDays !== null">{{ i18n.tsx._federationErrors.retention({ days: retentionDays }) }}</MkInfo>
				<div v-if="items.length === 0" :class="$style.caption" data-testid="federation-errors-empty">{{ i18n.ts._federationErrors.empty }}</div>
				<div v-else class="_gaps_s">
					<MkFolder v-for="e in items" :key="e.id" data-testid="federation-errors-row" :data-entry-id="e.id">
						<template #icon><i :class="directionIcon(e.direction)"></i></template>
						<template #label>{{ reasonLabel(e.reason) }}</template>
						<template #caption>
							<span :class="$style.head">
								<MkTime :time="e.lastSeenAt" mode="detail"/>
								<span>{{ directionLabel(e.direction) }}</span>
								<span :class="$style.remote">{{ e.actorUri ?? e.host }}</span>
								<span v-if="!e.verified" :class="$style.unverified" data-testid="federation-errors-unverified">{{ i18n.ts._federationErrors.unverified }}</span>
							</span>
						</template>
						<template #suffix>{{ i18n.tsx._federationErrors.count({ n: number(e.count) }) }}</template>
						<div class="_gaps_s">
							<MkInfo v-if="!e.verified" warn>{{ i18n.ts._federationErrors.unverifiedNote }}</MkInfo>
							<MkKeyValue oneline>
								<template #key>{{ i18n.ts.host }}</template>
								<template #value><MkA :to="`/instance-info/${e.host}`" class="_link">{{ e.host }}</MkA></template>
							</MkKeyValue>
							<MkKeyValue oneline>
								<template #key>{{ i18n.ts._federationErrors.actor }}</template>
								<template #value><span :class="$style.breakAll">{{ e.actorUri ?? i18n.ts._federationErrors.unknownActor }}</span></template>
							</MkKeyValue>
							<MkKeyValue v-if="e.localUserId !== null" oneline>
								<template #key>{{ i18n.ts._federationErrors.localUser }}</template>
								<template #value>
									<MkA :to="`/admin/user/${e.localUserId}`" class="_link">
										<MkAcct v-if="users.get(e.localUserId)" :user="users.get(e.localUserId)!"/>
										<span v-else-if="missingUserIds.has(e.localUserId)">{{ i18n.ts._federationErrors.missingUser }}</span>
										<span v-else class="_monospace">{{ e.localUserId }}</span>
									</MkA>
								</template>
							</MkKeyValue>
							<MkKeyValue oneline>
								<template #key>{{ i18n.ts._federationErrors.firstAt }}</template>
								<template #value><MkTime :time="e.createdAt" mode="detail"/></template>
							</MkKeyValue>
							<MkKeyValue oneline>
								<template #key>{{ i18n.ts._federationErrors.lastAt }}</template>
								<template #value><MkTime :time="e.lastSeenAt" mode="detail"/></template>
							</MkKeyValue>
							<MkKeyValue v-if="e.activityType !== null" oneline>
								<template #key>{{ i18n.ts._federationErrors.activityType }}</template>
								<template #value><span class="_monospace">{{ e.activityType }}</span></template>
							</MkKeyValue>
							<MkKeyValue v-if="e.activityId !== null" oneline>
								<template #key>{{ i18n.ts._federationErrors.activityId }}</template>
								<template #value><span class="_monospace" :class="$style.breakAll">{{ e.activityId }}</span></template>
							</MkKeyValue>
							<MkKeyValue v-if="e.httpStatus !== null" oneline>
								<template #key>{{ i18n.ts._federationErrors.httpStatus }}</template>
								<template #value><span class="_monospace" data-testid="federation-errors-status">{{ e.httpStatus }}</span></template>
							</MkKeyValue>
							<MkKeyValue v-if="e.message !== ''">
								<template #key>{{ i18n.ts._federationErrors.message }}</template>
								<template #value><span class="_monospace" :class="$style.breakAll" data-testid="federation-errors-message">{{ e.message }}</span></template>
							</MkKeyValue>
						</div>
					</MkFolder>
					<MkInfo v-if="moreError !== null" warn data-testid="federation-errors-load-more-error">{{ moreError }}</MkInfo>
					<MkButton v-if="hasMore" :disabled="busy" data-testid="federation-errors-load-more" @click="loadMore">{{ i18n.ts._federationErrors.loadMore }}</MkButton>
				</div>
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
import MkInput from '@/components/MkInput.vue';
import MkKeyValue from '@/components/MkKeyValue.vue';
import MkSelect from '@/components/MkSelect.vue';
import { useMkSelect } from '@/composables/use-mkselect.js';
import * as os from '@/os.js';
import { misskeyApi } from '@/utility/misskey-api.js';
import { i18n } from '@/i18n.js';
import { definePage } from '@/page.js';
import number from '@/filters/number.js';

// 利用者の画面・サーバーの画面から、絞り込んだ状態で開くための query (#4421)。
const props = withDefaults(defineProps<{
	host?: string;
	actor?: string;
	userId?: string;
	direction?: string;
	reason?: string;
}>(), {
	host: '',
	actor: '',
	userId: '',
	direction: '',
	reason: '',
});

const PAGE_SIZE = 30;

const DIRECTIONS: Elythia.FederationErrorDirection[] = ['inbound', 'outbound', 'key_fetch'];
// サーバーの federrlog.Reasons() と同じ並び (受信の署名 → 鍵 → 受信の処理 → 送信)。
const REASONS = [
	'signature_malformed', 'http_message_signature', 'header_unsigned', 'host_header_mismatch',
	'digest_missing', 'digest_invalid', 'digest_mismatch', 'date_skew',
	'signed_headers_too_large', 'no_actor',
	'key_fetch_failed', 'keyid_host_mismatch', 'key_not_found', 'key_unreadable',
	'signature_invalid', 'actor_mismatch', 'activity_id_host_mismatch',
	'invalid_activity', 'ld_signature_failed', 'processing_failed', 'unrelated_note',
	'unauthorized', 'forbidden', 'client_error', 'ed25519_rejected',
	'server_error', 'timeout', 'connection_failed',
] as const satisfies readonly Elythia.FederationErrorReason[];
// 型に理由が足されたのに、ここ (絞り込みの選択肢) に足し忘れたら型エラーにする。
const allReasonsListed: Exclude<Elythia.FederationErrorReason, typeof REASONS[number]> extends never ? true : never = true;
void allReasonsListed;

function directionLabel(d: Elythia.FederationErrorDirection): string {
	// 新しい向きをサーバーが先に足したときは、識別子のまま出す (空にしない)。
	return (i18n.ts._federationErrors._direction as Record<string, string | undefined>)[d] ?? d;
}

function reasonLabel(r: Elythia.FederationErrorReason): string {
	// 新しい理由をサーバーが先に足したときは、識別子のまま出す (空にしない)。
	return (i18n.ts._federationErrors._reason as Record<string, string | undefined>)[r] ?? r;
}

function directionIcon(d: Elythia.FederationErrorDirection): string {
	switch (d) {
		case 'inbound': return 'ti ti-inbox';
		case 'outbound': return 'ti ti-send';
		case 'key_fetch': return 'ti ti-key';
		default: return 'ti ti-alert-triangle';
	}
}

function pick<T extends string>(all: readonly T[], v: string): T | '' {
	return (all as readonly string[]).includes(v) ? v as T : '';
}

const host = ref(props.host);
const actor = ref(props.actor);
const userId = ref(props.userId);
const selectedUser = ref<Elythia.entities.UserLite | null>(null);

const {
	model: direction,
	def: directionDef,
} = useMkSelect({
	items: [
		{ label: i18n.ts._federationErrors.any, value: '' },
		...DIRECTIONS.map((d) => ({ label: directionLabel(d), value: d })),
	],
	initialValue: pick(DIRECTIONS, props.direction) as '' | Elythia.FederationErrorDirection,
});
const {
	model: reason,
	def: reasonDef,
} = useMkSelect({
	items: [
		{ label: i18n.ts._federationErrors.any, value: '' },
		...REASONS.map((r) => ({ label: reasonLabel(r), value: r })),
	],
	initialValue: pick(REASONS, props.reason) as '' | Elythia.FederationErrorReason,
});

const items = ref<Elythia.FederationError[] | null>(null);
const retentionDays = ref<number | null>(null);
const hasMore = ref(false);
// 取得できなかったときの文言。空の一覧を出すと「失敗が無い」と読めてしまう。
const error = ref<string | null>(null);
// 続きを引けなかったときの文言。読み込み済みの一覧は消さずに残す。
const moreError = ref<string | null>(null);
const busy = ref(false);
// 一覧のこちらの利用者。行には id しか無いので、まとめて引いて acct で出す。
const users = ref(new Map<string, Elythia.entities.UserLite>());
const missingUserIds = ref(new Set<string>());
// 読み込みに使った条件。「もっと見る」は、入力欄を書き換えた後でも同じ条件で続きを引く。
let applied: Omit<Elythia.Endpoints['admin/federation/errors']['req'], 'untilId' | 'limit'> = {};
// 古い要求の応答が、後から出した要求の結果を上書きしないように数える。
let generation = 0;

function errorMessage(err: unknown): string {
	const e = err as { code?: string; message?: string } | null;
	switch (e?.code) {
		case 'NO_SUCH_ACTOR': return i18n.ts._federationErrors.noSuchActor;
		case 'INVALID_HOST': return i18n.ts._federationErrors.invalidHost;
		case 'INVALID_ACTOR': return i18n.ts._federationErrors.invalidActor;
	}
	return `${i18n.ts._federationErrors.unavailable} ${e?.message ?? String(err)}`;
}

function currentFilters(): typeof applied {
	const f: typeof applied = {};
	if (host.value.trim() !== '') f.host = host.value.trim();
	if (actor.value.trim() !== '') f.actor = actor.value.trim();
	if (userId.value !== '') f.userId = userId.value;
	if (direction.value !== '') f.direction = direction.value;
	if (reason.value !== '') f.reason = reason.value;
	return f;
}

async function resolveUsers(list: Elythia.FederationError[]): Promise<void> {
	const ids = [...new Set(list.map((e) => e.localUserId).filter((id): id is string => id !== null))]
		.filter((id) => !users.value.has(id) && !missingUserIds.value.has(id));
	if (ids.length === 0) return;
	try {
		const found = await misskeyApi('users/show', { userIds: ids });
		for (const u of found) users.value.set(u.id, u);
		for (const id of ids) if (!users.value.has(id)) missingUserIds.value.add(id);
	} catch {
		// 名前を引けなくても一覧は出す (id のまま出る)。
	}
}

async function load(): Promise<void> {
	const gen = ++generation;
	const filters = currentFilters();
	busy.value = true;
	try {
		const res = await misskeyApi('admin/federation/errors', { ...filters, limit: PAGE_SIZE });
		if (gen !== generation) return;
		// 条件は成功してから覚える。失敗したときは前の一覧が残るので、続きはその条件で引く。
		applied = filters;
		items.value = res.items;
		retentionDays.value = res.retentionDays;
		hasMore.value = res.items.length === PAGE_SIZE;
		error.value = null;
		moreError.value = null;
		await resolveUsers(res.items);
	} catch (err) {
		if (gen !== generation) return;
		error.value = errorMessage(err);
	} finally {
		if (gen === generation) busy.value = false;
	}
}

async function loadMore(): Promise<void> {
	const last = items.value?.at(-1);
	if (last === undefined) return;
	const gen = generation;
	busy.value = true;
	try {
		const res = await misskeyApi('admin/federation/errors', { ...applied, limit: PAGE_SIZE, untilId: last.id });
		if (gen !== generation || items.value === null) return;
		items.value = [...items.value, ...res.items];
		hasMore.value = res.items.length === PAGE_SIZE;
		moreError.value = null;
		await resolveUsers(res.items);
	} catch (err) {
		if (gen !== generation) return;
		moreError.value = errorMessage(err);
	} finally {
		if (gen === generation) busy.value = false;
	}
}

function apply(): void {
	load();
}

function clearFilters(): void {
	host.value = '';
	actor.value = '';
	clearUser();
	direction.value = '';
	reason.value = '';
	load();
}

async function selectUser(): Promise<void> {
	const user = await os.selectUser({ includeSelf: true, localOnly: true });
	selectedUser.value = user;
	userId.value = user.id;
}

function clearUser(): void {
	selectedUser.value = null;
	userId.value = '';
}

async function resolveInitialUser(): Promise<void> {
	const id = userId.value;
	if (id === '') return;
	try {
		const user = await misskeyApi('users/show', { userId: id });
		// 待つ間に利用者を選び直していたら、そちらを残す。
		if (userId.value === id && selectedUser.value === null) selectedUser.value = user;
	} catch {
		// 引けなくても id のまま絞り込む。
	}
}

resolveInitialUser();
load();

definePage(() => ({
	title: i18n.ts._federationErrors.title,
	icon: 'ti ti-alert-triangle',
}));
</script>

<style lang="scss" module>
.caption {
	font-size: 0.9em;
	opacity: 0.8;
}

.fieldLabel {
	font-size: 0.85em;
	padding: 0 0 8px 0;
}

.userPick {
	display: flex;
	flex-wrap: wrap;
	gap: 8px;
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

.selects {
	display: flex;
	flex-wrap: wrap;
	gap: 12px;
}

.select {
	flex: 1;
	min-width: 200px;
	margin: 0;
}

.head {
	display: inline-flex;
	flex-wrap: wrap;
	gap: 4px 10px;
	align-items: center;
}

.remote {
	word-break: break-all;
}

.unverified {
	font-size: 0.85em;
	padding: 0 6px;
	border-radius: 4px;
	color: var(--MI_THEME-warn);
	border: solid 1px var(--MI_THEME-warn);
}

.breakAll {
	word-break: break-all;
}
</style>
