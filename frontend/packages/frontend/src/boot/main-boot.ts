/*
 * SPDX-FileCopyrightText: syuilo and misskey-project
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { createApp, defineAsyncComponent, markRaw, watch } from 'vue';
import { ui } from '@@/js/config.js';
import * as Misskey from 'misskey-js';
import { compareVersions } from 'compare-versions';
import { common } from './common.js';
import type { Component } from 'vue';
import type { Keymap } from '@/utility/hotkey.js';
import type { NightMeteorController } from '@/utility/night-meteor-effect.js';
import { i18n } from '@/i18n.js';
import { alert, confirm, popup, post, postFormComponent, preloadPostFormDialog } from '@/os.js';
import { useStream } from '@/stream.js';
import * as sound from '@/utility/sound.js';
import { $i } from '@/i.js';
import { instance } from '@/instance.js';
import { store } from '@/store.js';
import { reactionPicker } from '@/utility/reaction-picker.js';
import { miLocalStorage } from '@/local-storage.js';
import { claimAchievement, claimedAchievements } from '@/utility/achievements.js';
import { initializeSw } from '@/utility/initialize-sw.js';
import { emojiPicker } from '@/utility/emoji-picker.js';
import { mainRouter } from '@/router.js';
import { makeHotkey } from '@/utility/hotkey.js';
import { addCustomEmoji, removeCustomEmojis, updateCustomEmojis } from '@/custom-emojis.js';
import { prefer } from '@/preferences.js';
import { updateCurrentAccount } from '@/accounts.js';
import { misskeyApi } from '@/utility/misskey-api.js';
import { unisonReload } from '@/utility/unison-reload.js';
import { isBirthday } from '@/utility/is-birthday.js';
import { seasonalScreenEffectOf } from '@/utility/seasonal-screen-effect.js';
import { themeManager } from '@/theme.js';
import { runWhenIdle } from '@/utility/preloadable-component.js';

export async function mainBoot() {
	const { isClientUpdated, clientUpdate, lastVersion } = await common(async () => {
		// Elythia: タイムラインに固定の投稿フォームを出している人は、UI と並べて先に読み始める。
		// タイムラインより後に差し込まれて一覧がずれるのを避けるため (#3613、pages/timeline.vue)
		if ($i && prefer.s.showFixedPostForm) {
			postFormComponent.preload().catch(() => { /* タイムラインが読み込み直す */ });
		}

		let uiStyle = ui;
		const searchParams = new URLSearchParams(window.location.search);

		if (!$i) uiStyle = 'visitor';

		if (searchParams.has('zen')) uiStyle = 'zen';
		if (uiStyle === 'deck' && prefer.s['deck.useSimpleUiForNonRootPages'] && window.location.pathname !== '/') uiStyle = 'zen';

		if (searchParams.has('ui')) uiStyle = searchParams.get('ui');

		let rootComponent: Component;
		switch (uiStyle) {
			case 'zen':
				rootComponent = await import('@/ui/zen.vue').then(x => x.default);
				break;
			case 'deck':
				rootComponent = await import('@/ui/deck.vue').then(x => x.default);
				break;
			case 'visitor':
				rootComponent = await import('@/ui/visitor.vue').then(x => x.default);
				break;
			default:
				rootComponent = await import('@/ui/universal.vue').then(x => x.default);
				break;
		}

		return createApp(rootComponent);
	});

	reactionPicker.init();
	emojiPicker.init();

	if (isClientUpdated && $i) {
		// 判定に使った版をそのまま渡す。ダイアログ側で instance を読み直すと
		// 判定した版と表示する版が食い違いうる (#2939)。
		const { dispose } = popup(defineAsyncComponent(() => import('@/components/MkUpdated.vue')), {
			isMkGo: clientUpdate.isMkGo,
			updatedVersion: clientUpdate.version,
		}, {
			closed: () => dispose(),
		});
	}

	// 季節の演出は起動時にだけ判定し、出したら止めない。流れ星はこれを見て重ねないようにする (#3530)。
	let seasonalEffectShowing = false;
	try {
		if (prefer.s.enableSeasonalScreenEffect) {
			const effect = seasonalScreenEffectOf(new Date().getMonth() + 1, prefer.s.hemisphere);
			if (effect != null) {
				const SnowfallEffect = (await import('@/utility/snowfall-effect.js')).SnowfallEffect;
				new SnowfallEffect({
					sakura: effect === 'sakura',
				}).render();
				seasonalEffectShowing = true;
			}
		}
	} catch (error) {
		// console.error(error);
		console.error('Failed to initialise the seasonal screen effect canvas context:', error);
	}

	//#region Elythia: 夜空の流れ星 (#3530)
	{
		let nightMeteor: NightMeteorController | null = null;
		// 読み込みの途中で設定を切り替えられたときに、古い読み込みの結果を捨てるための番号。
		let generation = 0;
		watch(prefer.r.enableNightMeteorEffect, async (enabled) => {
			const current = ++generation;
			nightMeteor?.stop();
			nightMeteor = null;
			if (!enabled) return;
			try {
				const { startNightMeteorEffect } = await import('@/utility/night-meteor-effect.js');
				if (current !== generation) return;
				nightMeteor = startNightMeteorEffect(() => ({
					// store.s.darkMode はどちらの枠のテーマを使うかで、色そのものではない。テーマの
					// プレビュー中などは食い違うので、themeManager が付ける data-color-scheme を見る。
					darkMode: window.document.documentElement.dataset.colorScheme === 'dark',
					animation: prefer.s.animation,
					seasonalEffectShowing,
				}));
			} catch (error) {
				console.error('Failed to start the night meteor effect:', error);
			}
		}, { immediate: true });
		// テーマの切り替えは、色が当たった後の themeChanged で見直す。
		themeManager.on('themeChanged', () => {
			nightMeteor?.update();
		});
		watch(prefer.r.animation, () => {
			nightMeteor?.update();
		});
	}
	//#endregion

	if ($i) {
		// Elythia: 投稿フォームは起動時の JS に入れず、空き時間に先に読み込む (#3613、os.ts の post())
		runWhenIdle(() => {
			preloadPostFormDialog().catch(() => { /* post() で読み込み直す */ });
		});

		store.loaded.then(async () => {
			if (store.s.accountSetupWizard !== -1) {
				const { dispose } = popup(defineAsyncComponent(() => import('@/components/MkUserSetupDialog.vue')), {}, {
					closed: () => dispose(),
				});
			}
		});

		for (const announcement of ($i.unreadAnnouncements ?? []).filter(x => x.display === 'dialog')) {
			const { dispose } = popup(defineAsyncComponent(() => import('@/components/MkAnnouncementDialog.vue')), {
				announcement,
			}, {
				closed: () => dispose(),
			});
		}

		function onAnnouncementCreated(ev: { announcement: Misskey.entities.Announcement }) {
			const announcement = ev.announcement;
			if (announcement.display === 'dialog') {
				const { dispose } = popup(defineAsyncComponent(() => import('@/components/MkAnnouncementDialog.vue')), {
					announcement,
				}, {
					closed: () => dispose(),
				});
			}
		}

		if ($i.isDeleted) {
			alert({
				type: 'warning',
				text: i18n.ts.accountDeletionInProgress,
			});
		}

		const now = new Date();
		const m = now.getMonth() + 1;
		const d = now.getDate();

		if (isBirthday($i, now)) {
			claimAchievement('loggedInOnBirthday');
		}

		if (m === 1 && d === 1) {
			claimAchievement('loggedInOnNewYearsDay');
		}

		if ($i.loggedInDays >= 3) claimAchievement('login3');
		if ($i.loggedInDays >= 7) claimAchievement('login7');
		if ($i.loggedInDays >= 15) claimAchievement('login15');
		if ($i.loggedInDays >= 30) claimAchievement('login30');
		if ($i.loggedInDays >= 60) claimAchievement('login60');
		if ($i.loggedInDays >= 100) claimAchievement('login100');
		if ($i.loggedInDays >= 200) claimAchievement('login200');
		if ($i.loggedInDays >= 300) claimAchievement('login300');
		if ($i.loggedInDays >= 400) claimAchievement('login400');
		if ($i.loggedInDays >= 500) claimAchievement('login500');
		if ($i.loggedInDays >= 600) claimAchievement('login600');
		if ($i.loggedInDays >= 700) claimAchievement('login700');
		if ($i.loggedInDays >= 800) claimAchievement('login800');
		if ($i.loggedInDays >= 900) claimAchievement('login900');
		if ($i.loggedInDays >= 1000) claimAchievement('login1000');

		if ($i.notesCount > 0) claimAchievement('notes1');
		if ($i.notesCount >= 10) claimAchievement('notes10');
		if ($i.notesCount >= 100) claimAchievement('notes100');
		if ($i.notesCount >= 500) claimAchievement('notes500');
		if ($i.notesCount >= 1000) claimAchievement('notes1000');
		if ($i.notesCount >= 5000) claimAchievement('notes5000');
		if ($i.notesCount >= 10000) claimAchievement('notes10000');
		if ($i.notesCount >= 20000) claimAchievement('notes20000');
		if ($i.notesCount >= 30000) claimAchievement('notes30000');
		if ($i.notesCount >= 40000) claimAchievement('notes40000');
		if ($i.notesCount >= 50000) claimAchievement('notes50000');
		if ($i.notesCount >= 60000) claimAchievement('notes60000');
		if ($i.notesCount >= 70000) claimAchievement('notes70000');
		if ($i.notesCount >= 80000) claimAchievement('notes80000');
		if ($i.notesCount >= 90000) claimAchievement('notes90000');
		if ($i.notesCount >= 100000) claimAchievement('notes100000');

		if ($i.followersCount > 0) claimAchievement('followers1');
		if ($i.followersCount >= 10) claimAchievement('followers10');
		if ($i.followersCount >= 50) claimAchievement('followers50');
		if ($i.followersCount >= 100) claimAchievement('followers100');
		if ($i.followersCount >= 300) claimAchievement('followers300');
		if ($i.followersCount >= 500) claimAchievement('followers500');
		if ($i.followersCount >= 1000) claimAchievement('followers1000');

		const createdAtThreeYearsLater = new Date($i.createdAt);
		createdAtThreeYearsLater.setFullYear(createdAtThreeYearsLater.getFullYear() + 3);
		if (now >= createdAtThreeYearsLater) {
			claimAchievement('passedSinceAccountCreated3');
			claimAchievement('passedSinceAccountCreated2');
			claimAchievement('passedSinceAccountCreated1');
		} else {
			const createdAtTwoYearsLater = new Date($i.createdAt);
			createdAtTwoYearsLater.setFullYear(createdAtTwoYearsLater.getFullYear() + 2);
			if (now >= createdAtTwoYearsLater) {
				claimAchievement('passedSinceAccountCreated2');
				claimAchievement('passedSinceAccountCreated1');
			} else {
				const createdAtOneYearLater = new Date($i.createdAt);
				createdAtOneYearLater.setFullYear(createdAtOneYearLater.getFullYear() + 1);
				if (now >= createdAtOneYearLater) {
					claimAchievement('passedSinceAccountCreated1');
				}
			}
		}

		if (claimedAchievements.length >= 30) {
			claimAchievement('collectAchievements30');
		}

		if (!claimedAchievements.includes('justPlainLucky')) {
			let justPlainLuckyTimer: number | null = null;
			let lastVisibilityChangedAt = Date.now();

			function claimPlainLucky() {
				if (window.document.visibilityState !== 'visible') {
					if (justPlainLuckyTimer != null) window.clearTimeout(justPlainLuckyTimer);
					return;
				}

				if (Math.floor(Math.random() * 20000) === 0) {
					claimAchievement('justPlainLucky');
				} else {
					justPlainLuckyTimer = window.setTimeout(claimPlainLucky, 1000 * 10);
				}
			}

			window.addEventListener('visibilitychange', () => {
				const now = Date.now();

				if (window.document.visibilityState === 'visible') {
					// タブを高速で切り替えたら取得処理が何度も走るのを防ぐ
					if ((now - lastVisibilityChangedAt) < 1000 * 10) {
						justPlainLuckyTimer = window.setTimeout(claimPlainLucky, 1000 * 10);
					} else {
						claimPlainLucky();
					}
				} else if (justPlainLuckyTimer != null) {
					window.clearTimeout(justPlainLuckyTimer);
					justPlainLuckyTimer = null;
				}

				lastVisibilityChangedAt = now;
			}, { passive: true });

			claimPlainLucky();
		}

		if (!claimedAchievements.includes('client30min')) {
			window.setTimeout(() => {
				claimAchievement('client30min');
			}, 1000 * 60 * 30);
		}

		if (!claimedAchievements.includes('client60min')) {
			window.setTimeout(() => {
				claimAchievement('client60min');
			}, 1000 * 60 * 60);
		}

		// 邪魔
		//const lastUsed = miLocalStorage.getItem('lastUsed');
		//if (lastUsed) {
		//	const lastUsedDate = parseInt(lastUsed, 10);
		//	// 二時間以上前なら
		//	if (Date.now() - lastUsedDate > 1000 * 60 * 60 * 2) {
		//		toast(i18n.tsx.welcomeBackWithName({
		//			name: $i.name || $i.username,
		//		}));
		//	}
		//}
		//miLocalStorage.setItem('lastUsed', Date.now().toString());

		// Elythia: 本家への寄付のお願い (MkDonation) は出さない。Elythia の利用者に本家への寄付を
		// 勧める形になり、運営者の意図とも食い違うため。本家の寄付の案内は「Misskeyについて」に残る

		const modifiedVersionMustProminentlyOfferInAgplV3Section13Read = miLocalStorage.getItem('modifiedVersionMustProminentlyOfferInAgplV3Section13Read');
		if (modifiedVersionMustProminentlyOfferInAgplV3Section13Read !== 'true' && instance.repositoryUrl !== 'https://github.com/misskey-dev/misskey') {
			const { dispose } = popup(defineAsyncComponent(() => import('@/components/MkSourceCodeAvailablePopup.vue')), {}, {
				closed: () => dispose(),
			});
		}

		if (store.s.realtimeMode) {
			const stream = useStream();

			let reloadDialogShowing = false;
			stream.on('_disconnected_', async () => {
				if (prefer.s.serverDisconnectedBehavior === 'reload') {
					window.location.reload();
				} else if (prefer.s.serverDisconnectedBehavior === 'dialog') {
					if (reloadDialogShowing) return;
					reloadDialogShowing = true;
					const { canceled } = await confirm({
						type: 'warning',
						title: i18n.ts.disconnectedFromServer,
						text: i18n.ts.reloadConfirm,
					});
					reloadDialogShowing = false;
					if (!canceled) {
						window.location.reload();
					}
				}
			});

			// 接続が確立したら未読通知の件数をサーバーの値へ揃える。
			//
			// バッジの件数はサーバーが持っておらず、unreadNotification (+1) と
			// readAllNotifications (0) という差分イベントだけで同期している。これらは
			// pub/sub なので、切断していた間に発行された分は再送されない。
			// readAllNotifications を取りこぼすとサーバー側の既読位置だけが先に進み、
			// 暗黙既読 (通知一覧の取得 / WebSocket の readNotification) からは
			// 「既読位置が動いたとき」という発行条件を満たさなくなるため、
			// 次の通知を受け取って読むまでバッジが残り続ける。
			//
			// **$i を丸ごと取り直さない。** refreshCurrentAccount() は取得に失敗すると
			// サインアウトして localStorage ごと消す経路を持つ (トークンが無効・削除・凍結と
			// 確かめられたとき。accounts.ts の isAccountDeleted)。
			// サーバー再起動の直後は一時的な認証失敗が起こりうるうえ、再接続は全タブ
			// 全ユーザーで同時に走るので、そこへ繋ぐと巻き添えでサインアウトさせうる。
			// 未読の 2 フィールドだけを部分適用し、失敗は無視する。
			let unreadCountGeneration = 0;
			let unreadResyncInFlight = false;
			// 初回接続はブート時の refreshCurrentAccount と重複するので抑止する。
			// 「_disconnected_ を見たか」では判別しない。_disconnected_ は state が
			// 'connected' になった後の close でしか出ないので、一度も繋がらないまま
			// 復帰した場合 (オフラインで開いた PWA、停止中のサーバーへ繋いだタブ) に
			// 出ない。そこはブート時の取得も失敗しているので、最も揃えたい場面になる。
			let lastUnreadResyncAt = Date.now();
			const unreadResyncInterval = 30 * 1000;
			// 失敗したときはこの間隔まで詰める。再接続はほぼ即時 (misskey-js の
			// minReconnectionDelay は 1ms) なので、素の 30 秒だと「起動途中の
			// サーバーに繋がって /api/i が 502 → 直後に再接続」で抑止され、
			// **そのタブは以降ずっと stale** になる。直しに来た症状そのもの。
			const unreadResyncRetryInterval = 5 * 1000;
			// 全クライアントが同時に再接続するので /api/i を散らす。バッジの再同期に
			// 秒単位の即時性は要らないので広めに取る。
			const unreadResyncJitter = 10 * 1000;

			const resyncUnreadNotificationCount = async () => {
				if (unreadResyncInFlight) return;
				if (Date.now() - lastUnreadResyncAt < unreadResyncInterval) return;
				unreadResyncInFlight = true;
				// 失敗しても間隔を空けたいので、成功時ではなく試行時に更新する。
				lastUnreadResyncAt = Date.now();
				try {
					await new Promise(resolve => window.setTimeout(resolve, Math.random() * unreadResyncJitter));
					const generation = unreadCountGeneration;
					const me = await misskeyApi('i');
					// 飛行中に差分イベントが来ていたら、そちらのほうが新しい。
					if (generation !== unreadCountGeneration) return;
					updateCurrentAccount({
						hasUnreadNotification: me.hasUnreadNotification,
						unreadNotificationsCount: me.unreadNotificationsCount,
					});
				} catch {
					// 一時的な失敗は次の再接続で取り直せばよい。ここでサインアウトや
					// ダイアログに倒さないことがこの実装の主眼。次の再接続がすぐ来ても
					// 拾えるよう、抑止だけ短く巻き戻す。
					lastUnreadResyncAt = Date.now() - (unreadResyncInterval - unreadResyncRetryInterval);
				} finally {
					unreadResyncInFlight = false;
				}
			};

			stream.on('_connected_', () => {
				resyncUnreadNotificationCount();
			});

			stream.on('emojiAdded', emojiData => {
				addCustomEmoji(emojiData.emoji);
			});

			stream.on('emojiUpdated', emojiData => {
				updateCustomEmojis(emojiData.emojis);
			});

			stream.on('emojiDeleted', emojiData => {
				removeCustomEmojis(emojiData.emojis);
			});

			stream.on('announcementCreated', onAnnouncementCreated);

			const main = markRaw(stream.useChannel('main', null, 'System'));

			// 自分の情報が更新されたとき
			main.on('meUpdated', i => {
				// meUpdated は第 3 の書き手になりうるが、**未読を載せる producer と
				// 載せない producer がある**。mk-go では 2FA 系だけが実値を載せ
				// (meDetailedWithUnread)、プロフィール更新 / pin の経路は
				// PackUserDetailed = UserDetailed を送るのでキー自体が無い
				// (未読 2 フィールドは MeDetailed 側の宣言)。部分 merge の
				// publishMeUpdatedPartial も指定 field しか持たない。
				//
				// **載っていないのに世代を上げてはいけない。** 飛行中の resync が
				// 捨てられたうえで誰も正しい値を書かないので、バッジが stale の
				// まま次の再接続まで残る = 直しに来た症状そのものになる。
				if ('unreadNotificationsCount' in i) unreadCountGeneration++;
				updateCurrentAccount(i);
			});

			// generation は飛行中の resync が古いスナップショットで上書きするのを防ぐ。
			main.on('readAllNotifications', () => {
				unreadCountGeneration++;
				updateCurrentAccount({
					hasUnreadNotification: false,
					unreadNotificationsCount: 0,
				});
			});

			main.on('unreadNotification', () => {
				unreadCountGeneration++;
				const unreadNotificationsCount = ($i?.unreadNotificationsCount ?? 0) + 1;
				updateCurrentAccount({
					hasUnreadNotification: true,
					unreadNotificationsCount,
				});
			});

			main.on('newChatMessage', () => {
				updateCurrentAccount({ hasUnreadChatMessages: true });
				sound.playMisskeySfx('chatMessage');
			});

			main.on('readAllAnnouncements', () => {
				updateCurrentAccount({ hasUnreadAnnouncement: false });
			});

			// 個人宛てお知らせが発行されたとき
			main.on('announcementCreated', onAnnouncementCreated);
		}
	}

	// shortcut
	let safemodeRequestCount = 0;
	let safemodeRequestTimer: number | null = null;
	let isDarkModeConfirmShowing = false;
	const keymap = {
		'p|n': () => {
			if ($i == null) return;
			post();
		},
		'd': async () => {
			const value = !store.s.darkMode;
			if (prefer.s.syncDeviceDarkMode) {
				if (isDarkModeConfirmShowing) return;
				isDarkModeConfirmShowing = true;
				const { canceled } = await confirm({
					type: 'question',
					text: i18n.tsx.switchDarkModeManuallyWhenSyncEnabledConfirm({ x: i18n.ts.syncDeviceDarkMode }),
				}).finally(() => {
					isDarkModeConfirmShowing = false;
				});
				if (canceled) return;

				prefer.commit('syncDeviceDarkMode', false);
				store.set('darkMode', value);
			} else {
				store.set('darkMode', value);
			}
		},
		's': () => {
			mainRouter.push('/search');
		},
		'g': {
			callback: () => {
				// mを5回押すとセーフモードに入る
				safemodeRequestCount++;
				if (safemodeRequestCount >= 5) {
					miLocalStorage.setItem('isSafeMode', 'true');
					unisonReload();
				} else {
					if (safemodeRequestTimer != null) {
						window.clearTimeout(safemodeRequestTimer);
					}
					safemodeRequestTimer = window.setTimeout(() => {
						safemodeRequestCount = 0;
					}, 300);
				}
			},
			allowRepeat: true,
		},
	} as const satisfies Keymap;
	window.document.addEventListener('keydown', makeHotkey(keymap), { passive: false });

	initializeSw();
}
