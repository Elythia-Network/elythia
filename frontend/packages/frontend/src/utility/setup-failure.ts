/*
 * SPDX-FileCopyrightText: Elythia-Network
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { getCurrentInstance, onErrorCaptured } from 'vue';
import type { VNode } from 'vue';

/**
 * Whether the info passed to onErrorCaptured says that setup() failed.
 * Production builds of Vue pass a URL that ends with the error code instead of the description.
 */
export function isSetupFailure(info: string): boolean {
	return info === 'setup function' || info.endsWith('#runtime-0');
}

/**
 * Calls back with the key of the component that the current component renders directly, when its setup() fails.
 */
export function onSetupFailure(callback: (key: VNode['key']) => void): void {
	const self = getCurrentInstance();

	// 失敗したsetup()の部品を、Vueは空のまま描き終えたことにする。放っておくと、読み込み中の表示も消えて空白になる。
	// 描いた後のエラーや、中の部品の失敗は知らせない。画面を置き換えると、編集中の内容を消してしまうため。
	// エラーは止めずに上へ流す。止めると、コンソールに出なくなる
	onErrorCaptured((_err, failed, info) => {
		if (failed == null || !isSetupFailure(info)) return;
		let instance = failed.$;
		// defineAsyncComponent で読み込むページは、間に1つ部品が挟まる。key はそちらに付く
		if (instance.parent?.type.name === 'AsyncComponentWrapper') instance = instance.parent;
		const owner = instance.parent?.type.name === 'KeepAlive' ? instance.parent.parent : instance.parent;
		if (owner === self) callback(instance.vnode.key);
	});
}
