/*
 * SPDX-FileCopyrightText: syuilo and misskey-project
 * SPDX-License-Identifier: AGPL-3.0-only
 */

import { cleanup, fireEvent, render, waitFor, type RenderResult } from '@testing-library/vue';
import { afterEach, expect, test, vi } from 'vitest';
import MkDrive from '@/components/MkDrive.vue';
import MkStickyContainer from '@/components/global/MkStickyContainer.vue';
import { apiWithDialog, contextMenu, popupMenu } from '@/os.js';
import { i18n } from '@/i18n.js';
import type { MenuSwitch } from '@/types/menu.js';
import type { entities } from 'misskey-js';

// Elythia: 本家はこの 2 つを .storybook/fakes.js から読むが、Storybook は #4027 で外したので、
// 使う分だけをここに置く (中身は本家 2026.12.0 の fakes.ts と同じ。URL だけ仮の値にした)。
function file(isSensitive = false): entities.DriveFile {
	return {
		id: 'somefileid',
		createdAt: '2016-12-28T22:49:51.000Z',
		name: 'somefile.jpg',
		type: 'image/jpeg',
		md5: 'f6fc51c73dc21b1fb85ead2cdf57530a',
		size: 77752,
		isSensitive,
		blurhash: 'eQAmoa^-MH8w9ZIvNLSvo^$*MwRPbwtSxutRozjEiwR.RjWBoeozog',
		properties: {
			width: 1024,
			height: 270,
		},
		url: 'https://example.test/fedi.jpg',
		thumbnailUrl: 'https://example.test/fedi.jpg',
		comment: null,
		folderId: null,
		folder: null,
		userId: null,
		user: null,
	};
}

function folder(id = 'somefolderid', name = 'Some Folder', parentId: string | null = null): entities.DriveFolder {
	return {
		id,
		createdAt: '2016-12-28T22:49:51.000Z',
		name,
		parentId,
	};
}

vi.mock('@/os.js', () => ({ contextMenu: vi.fn(), popupMenu: vi.fn(), apiWithDialog: vi.fn() }));
vi.mock('@/preferences.js', () => ({ prefer: { s: {}, r: { enableInfiniteScroll: { value: false } } } }));
vi.mock('@/utility/drive.js', () => ({ selectDriveFolder: vi.fn().mockResolvedValue({ canceled: false, folders: [null] }) }));

const subfolder = folder('subfolder', 'Subfolder');
const rootFile = { ...file(), id: 'root-file', name: 'Root file', type: 'text/plain' };
const nestedFile = { ...rootFile, id: 'nested-file', name: 'Nested file', folderId: subfolder.id };

function renderDrive(select: 'file' | null = null): RenderResult {
	vi.spyOn(window, 'fetch').mockImplementation(async (input, init) => {
		const request = new Request(input, init);
		const { folderId } = await request.json() as { folderId: string | null };
		const { pathname } = new URL(request.url);
		switch (pathname) {
			case '/api/drive/folders/show': return Response.json(subfolder);
			case '/api/drive/folders': return Response.json(folderId ? [] : [subfolder]);
			case '/api/drive/files': return Response.json(folderId ? [nestedFile] : [rootFile]);
			default: throw new Error(`Unexpected request: ${pathname}`);
		}
	});
	return render(MkDrive, {
		props: { select, multiple: select === 'file' },
		global: {
			components: { MkStickyContainer },
			directives: { anim: {}, appear: {} },
			stubs: { MkLoading: true, MkTip: true, MkDriveFileThumbnail: true },
		},
	});
}

afterEach(() => {
	cleanup();
	vi.restoreAllMocks();
	vi.clearAllMocks();
});

test('Exiting Drive edit mode clears the selection before moving files from another folder', async () => {
	const drive = renderDrive();
	const menuButton = drive.getByRole('button');
	await fireEvent.click(menuButton);
	const edit = vi.mocked(popupMenu).mock.lastCall?.[0].find((item): item is MenuSwitch => item != null && 'type' in item && item.type === 'switch');
	if (!edit) throw new Error('Edit switch is missing');

	edit.ref.value = true;
	await fireEvent.click(await drive.findByText(rootFile.name));
	edit.ref.value = false;
	await fireEvent.click(drive.getByTitle(subfolder.name));
	const fileInSubfolder = await drive.findByText(nestedFile.name);
	edit.ref.value = true;
	await fireEvent.click(fileInSubfolder);
	await fireEvent.contextMenu(fileInSubfolder);
	const move = vi.mocked(contextMenu).mock.lastCall?.[0].find(item => item && 'action' in item && 'text' in item && item.text === i18n.ts.move);
	if (!move || !('action' in move)) throw new Error('Move action is missing');
	move.action(new PointerEvent('click'));

	await waitFor(() => expect(apiWithDialog).toHaveBeenCalledWith('drive/files/move-bulk', { fileIds: [nestedFile.id], folderId: null }));
});

test('The file picker keeps files selected across folders', async () => {
	const drive = renderDrive('file');

	await fireEvent.click(await drive.findByText(rootFile.name));
	await fireEvent.click(drive.getByTitle(subfolder.name));
	await fireEvent.click(await drive.findByText(nestedFile.name));

	expect(drive.emitted('changeSelectedFiles')?.at(-1)).toEqual([[rootFile, nestedFile]]);
});

// Elythia: 編集モードのままフォルダを移ると、選択を空にする (本家 2026.12.0 の形。#4158 では
// フォルダをまたいで残していた)。
test('Changing folders in Drive edit mode clears the selection', async () => {
	const drive = renderDrive();
	await fireEvent.click(drive.getByRole('button'));
	const edit = vi.mocked(popupMenu).mock.lastCall?.[0].find((item): item is MenuSwitch => item != null && 'type' in item && item.type === 'switch');
	if (!edit) throw new Error('Edit switch is missing');

	edit.ref.value = true;
	await fireEvent.click(await drive.findByText(rootFile.name));
	expect(drive.emitted('changeSelectedFiles')?.at(-1)).toEqual([[rootFile]]);
	await fireEvent.click(drive.getByTitle(subfolder.name));
	await drive.findByText(nestedFile.name);

	expect(drive.emitted('changeSelectedFiles')?.at(-1)).toEqual([[]]);
});
