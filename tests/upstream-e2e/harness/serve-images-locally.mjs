import { readFileSync, writeFileSync } from 'node:fs';

const drivePath = process.argv[2];
if (!drivePath) {
	throw new Error('usage: node serve-images-locally.mjs <upstream test/e2e/drive.ts>');
}

// 本家のテストは、サーバーに取り込ませる画像を 127.0.0.1 で配る。Elythia は loopback への
// 取得を断るので、mkgo.yml の allowedPrivateNetworks で許した 127.0.0.3 で配らせる
// (127.0.0.1 を許さない理由は mkgo.yml にある)。形が見つからなければ落とす。
const original = 'const baseUrl = await server.listen({ host: \'127.0.0.1\', port: 0 });';
const rewritten = 'const baseUrl = await server.listen({ host: \'127.0.0.3\', port: 0 });';

const source = readFileSync(drivePath, 'utf8');
if (!source.includes(rewritten)) {
	const count = source.split(original).length - 1;
	if (count !== 1) {
		throw new Error(`expected one image server in ${drivePath}, found ${count}; update serve-images-locally.mjs`);
	}
	writeFileSync(drivePath, source.replace(original, rewritten));
}
