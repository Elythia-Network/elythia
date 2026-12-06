<!--
SPDX-FileCopyrightText: Elythia-Network
SPDX-License-Identifier: AGPL-3.0-only
-->

<!--
	Elythia: 定期処理 (cron) の最後の実行 (#3050)。純正 backend にはこの endpoint が無い。
	止まった定期処理と、最後の回が失敗した定期処理を上に出す。
-->
<template>
<MkFolder :defaultOpen="true" data-testid="cron-jobs">
	<template #icon><i class="ti ti-clock-play"></i></template>
	<template #label>{{ i18n.ts._cronJobs.title }}</template>
	<template v-if="report !== null" #suffix>{{ problemCount > 0 ? i18n.tsx._cronJobs.problems({ n: problemCount }) : i18n.ts._cronJobs.allFine }}</template>
	<div class="_gaps_s">
		<div :class="$style.caption">{{ i18n.ts._cronJobs.description }}</div>
		<div class="_buttons">
			<MkButton small :disabled="loading" data-testid="cron-jobs-reload" @click="load"><i class="ti ti-refresh"></i> {{ i18n.ts.reload }}</MkButton>
		</div>
		<MkInfo v-if="unavailable" warn>{{ i18n.ts._cronJobs.unavailable }}</MkInfo>
		<MkLoading v-else-if="report === null"/>
		<template v-else>
			<div v-if="report.jobs.length === 0" :class="$style.empty">{{ i18n.ts._cronJobs.noJobs }}</div>
			<div v-else :class="$style.tableWrap">
				<table :class="$style.table">
					<thead>
						<tr>
							<th>{{ i18n.ts._cronJobs.job }}</th>
							<th>{{ i18n.ts._cronJobs.schedule }}</th>
							<th>{{ i18n.ts._cronJobs.lastRun }}</th>
							<th>{{ i18n.ts._cronJobs.processed }}</th>
							<th>{{ i18n.ts._cronJobs.lastActive }}</th>
							<th>{{ i18n.ts._cronJobs.nextRun }}</th>
						</tr>
					</thead>
					<tbody>
						<tr v-for="job in sortedJobs" :key="job.taskType" :class="{ [$style.problem]: job.stale || job.failed }" data-testid="cron-jobs-row">
							<td>
								<div class="_monospace" :class="$style.name">{{ job.taskType }}</div>
								<div v-if="job.plugin" :class="$style.sub">{{ i18n.tsx._cronJobs.plugin({ name: job.plugin }) }}</div>
								<div v-if="job.stale" :class="$style.bad">{{ i18n.ts._cronJobs.stale }}</div>
							</td>
							<td class="_monospace">{{ job.cron }}</td>
							<td>
								<template v-if="job.last">
									<MkTime :time="job.last.startedAt"/>
									<div :class="[$style.result, $style[resultTone(job.last.result)]]">{{ resultLabel(job.last.result) }}<template v-if="job.last.result !== 'running'"> · {{ duration(job.last.durationMs) }}</template></div>
									<div v-if="job.last.error" :class="[$style.error, '_monospace']">{{ job.last.error }}</div>
								</template>
								<span v-else :class="$style.sub">{{ i18n.ts._cronJobs.neverRun }}</span>
							</td>
							<td>{{ job.last?.processed != null ? number(job.last.processed) : '—' }}</td>
							<td>
								<MkTime v-if="job.last?.lastActiveAt" :time="job.last.lastActiveAt"/>
								<span v-else>—</span>
							</td>
							<td>
								<MkTime v-if="job.nextRunAt" :time="job.nextRunAt" mode="absolute"/>
								<span v-else>—</span>
							</td>
						</tr>
					</tbody>
				</table>
			</div>
			<div :class="$style.caption">{{ i18n.tsx._cronJobs.note({ timeZone: report.timeZone }) }}</div>
		</template>
	</div>
</MkFolder>
</template>

<script lang="ts" setup>
import { computed, onMounted, ref } from 'vue';
import type * as Elythia from 'elythia-js';
import MkFolder from '@/components/MkFolder.vue';
import MkInfo from '@/components/MkInfo.vue';
import MkButton from '@/components/MkButton.vue';
import MkLoading from '@/components/global/MkLoading.vue';
import MkTime from '@/components/global/MkTime.vue';
import { i18n } from '@/i18n.js';
import { misskeyApi } from '@/utility/misskey-api.js';

const report = ref<Elythia.CronJobsReport | null>(null);
const unavailable = ref(false);
const loading = ref(false);

// 止まったものと失敗したものを上に出す。同じ組の中は名前の順 (応答の順)。
const sortedJobs = computed(() => {
	const jobs = report.value?.jobs ?? [];
	const rank = (j: Elythia.CronJob) => (j.stale ? 0 : j.failed ? 1 : 2);
	return [...jobs].sort((a, b) => rank(a) - rank(b));
});

const problemCount = computed(() => (report.value?.jobs ?? []).filter(j => j.stale || j.failed).length);

function resultLabel(r: Elythia.CronJobRun['result']): string {
	switch (r) {
		case 'running': return i18n.ts._cronJobs.running;
		case 'success': return i18n.ts._cronJobs.success;
		case 'aborted': return i18n.ts._cronJobs.aborted;
		default: return i18n.ts._cronJobs.failure;
	}
}

function resultTone(r: Elythia.CronJobRun['result']): 'ok' | 'warn' | 'error' {
	switch (r) {
		case 'success': return 'ok';
		case 'running':
		case 'aborted': return 'warn';
		default: return 'error';
	}
}

const number = (n: number) => n.toLocaleString();

// 所要時間は秒より短ければミリ秒、分より短ければ秒、それ以上は分で出す。
function duration(ms: number): string {
	if (ms < 1000) return `${ms}ms`;
	if (ms < 60_000) return `${(ms / 1000).toFixed(1).replace(/\.0$/, '')}s`;
	return `${Math.round(ms / 60_000)}min`;
}

async function load() {
	loading.value = true;
	unavailable.value = false;
	try {
		report.value = await misskeyApi('admin/queue/cron-jobs', {});
	} catch {
		report.value = null;
		unavailable.value = true;
	} finally {
		loading.value = false;
	}
}

onMounted(load);
</script>

<style lang="scss" module>
.caption {
	font-size: 0.9em;
	opacity: 0.8;
}

.empty {
	opacity: 0.7;
	font-size: 0.9em;
}

.tableWrap {
	overflow-x: auto;
}

.table {
	width: 100%;
	border-collapse: collapse;
	font-size: 0.9em;

	th, td {
		padding: 6px 8px;
		text-align: left;
		border-bottom: solid 0.5px var(--MI_THEME-divider);
		vertical-align: top;
	}
}

.problem {
	background: color-mix(in srgb, var(--MI_THEME-error) 8%, transparent);
}

.name {
	word-break: break-all;
}

.sub {
	font-size: 0.85em;
	opacity: 0.8;
}

.bad {
	font-size: 0.85em;
	font-weight: bold;
	color: var(--MI_THEME-error);
}

.result {
	font-size: 0.85em;

	&.ok { color: var(--MI_THEME-success); }
	&.warn { color: var(--MI_THEME-warn); }
	&.error { color: var(--MI_THEME-error); }
}

.error {
	font-size: 0.8em;
	opacity: 0.85;
	word-break: break-all;
}
</style>
