import { readFileSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';

const testDir = process.argv[2];
if (!testDir) {
	throw new Error('usage: node wait-for-stream.mjs <upstream test>');
}

// 本家のテストは、完了の通知を受け取るストリームの接続を待たずに、URL からの取り込みを頼む。
// 画像を手元から配ると取り込みが先に終わり、通知を取りこぼして時間切れになる (#4565)。
// 接続できてから頼む形にする。元の形も書き換えた後の形も無ければ落とす (黙って何もしないと、
// 競合したまま流れる)。
const edits = [
	['utils.ts',
		'\ttimeout = 60 * 1000): Promise<T> {\n\tlet ws: WebSocket;\n\tconst p = new Promise<T>(async (resolve) => {\n\t\tws = await connectStream(user, channel, (msg) => {\n\t\t\tif (cond(msg)) {\n\t\t\t\tresolve(extractor(msg));\n\t\t\t}\n\t\t});\n\t}).finally(() => {\n\t\tws.close();\n\t});\n\n\treturn timeoutPromise(p, timeout);\n',
		'\ttimeout = 60 * 1000): Promise<T> & { connected: Promise<WebSocket> } {\n\tlet ws: WebSocket;\n\tlet connected!: Promise<WebSocket>;\n\tconst p = new Promise<T>(async (resolve) => {\n\t\tconnected = connectStream(user, channel, (msg) => {\n\t\t\tif (cond(msg)) {\n\t\t\t\tresolve(extractor(msg));\n\t\t\t}\n\t\t});\n\t\tws = await connected;\n\t}).finally(() => {\n\t\tws.close();\n\t});\n\n\treturn Object.assign(timeoutPromise(p, timeout), { connected });\n'],
	['utils.ts',
		'\t\t60 * 1000,\n\t);\n\n\tawait api(\'drive/files/upload-from-url\', {\n',
		'\t\t60 * 1000,\n\t);\n\tawait catcher.connected;\n\n\tawait api(\'drive/files/upload-from-url\', {\n'],
	['e2e/drive.ts',
		'\t\t\t10 * 1000);\n\n\t\tconst res = await api(\'drive/files/upload-from-url\', {\n',
		'\t\t\t10 * 1000);\n\t\tawait catcher.connected;\n\n\t\tconst res = await api(\'drive/files/upload-from-url\', {\n'],
];

const sources = new Map();
for (const [name, before, after] of edits) {
	const file = join(testDir, name);
	const source = sources.get(file) ?? readFileSync(file, 'utf8');
	if (source.includes(after)) continue;
	const count = source.split(before).length - 1;
	if (count !== 1) {
		throw new Error(`expected one place to wait for the stream in ${file}, found ${count}; update wait-for-stream.mjs`);
	}
	sources.set(file, source.replace(before, () => after));
}
for (const [file, source] of sources) writeFileSync(file, source);
