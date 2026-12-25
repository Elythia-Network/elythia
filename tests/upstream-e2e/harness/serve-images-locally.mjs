import { readdirSync, readFileSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';

const e2eDir = process.argv[2];
if (!e2eDir) {
	throw new Error('usage: node serve-images-locally.mjs <upstream test/e2e>');
}

// 本家のテストは raw.githubusercontent.com の画像をサーバーに取り込ませるので、配信元が
// 応答しないと、変更と関係なく落ちる (#4565)。test-server-mkgo/entry.ts が配る手元の画像へ
// 向け直す。どれか 1 つでも見つからないか、知らない画像が残っていれば落とす (黙って何も
// しないと、外へ取りに行く形に戻っても気づけない)。
const base = 'http://127.0.0.3:63812/';
const external = 'https://raw.githubusercontent.com/';
const images = {
	'misskey-dev/misskey/develop/packages/backend/test/resources/192.jpg': '192.jpg',
	'misskey-dev/misskey/develop/packages/backend/test/resources/192.png': '192.png',
	'misskey-dev/assets/main/public/icon.png': 'icon.png',
};

const files = readdirSync(e2eDir, { recursive: true }).filter(f => f.endsWith('.ts')).map(f => join(e2eDir, f));
const found = new Set();
const unknown = [];
const rewritten = new Map();
for (const file of files) {
	const original = readFileSync(file, 'utf8');
	let source = original;
	for (const [from, to] of Object.entries(images)) {
		source = source.replaceAll(`'${external}${from}'`, `'${base}${to}'`);
		// 2 回目に流したときは、書き換えた後の形が既にある。
		if (source.includes(`'${base}${to}'`)) found.add(from);
	}
	for (const [i, line] of source.split('\n').entries()) {
		// uploadUrl は、別のホストの画像も見つける。
		if (line.includes(external) || /uploadUrl\([^)]*['"`]https?:/.test(line.replaceAll(base, ''))) unknown.push(`${file}:${i + 1}: ${line.trim()}`);
	}
	if (source !== original) rewritten.set(file, source);
}

const missing = Object.keys(images).filter(from => !found.has(from));
if (missing.length > 0 || unknown.length > 0) {
	throw new Error(`the images the upstream e2e uses have changed; update serve-images-locally.mjs and test-server-mkgo/entry.ts\nnot found: ${missing.join(', ') || 'none'}\nunknown:\n${unknown.join('\n') || 'none'}`);
}
for (const [file, source] of rewritten) writeFileSync(file, source);
