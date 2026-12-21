import { readFileSync, writeFileSync } from 'node:fs';

const usersPath = process.argv[2];
if (!usersPath) {
	throw new Error('usage: node extend-user-lite-dto.mjs <upstream test/e2e/users.ts>');
}

let source = readFileSync(usersPath, 'utf8');

// 本家の期待 DTO に、Elythia 固有の項目を足す。どれも形を確かめてから置き換え、
// 見つからなければ落とす (黙って何もしないと、期待値が古いまま検査が通る)。
const patches = [
	{
		name: 'userLite',
		original: '\t\t\tonlineStatus: user.onlineStatus,\n\t\t\tbadgeRoles: user.badgeRoles,\n',
		extended: '\t\t\tonlineStatus: user.onlineStatus,\n'
			+ '\t\t\t// Elythia のローカル登録 fixture は federationStatus が "on"。期待値を固定する。\n'
			+ '\t\t\tfederationStatus: user.host === null ? \'on\' : undefined,\n'
			+ '\t\t\tbadgeRoles: user.badgeRoles,\n',
	},
	{
		name: 'meDetailed',
		original: '\t\t\tisExplorable: user.isExplorable,\n',
		extended: '\t\t\tisExplorable: user.isExplorable,\n'
			+ '\t\t\t// Elythia は本人の応答に、猫でも「にゃ」化しない設定を常に載せる (#4499)。\n'
			+ '\t\t\tspeakAsCat: user.speakAsCat,\n',
	},
];

for (const { name, original, extended } of patches) {
	if (source.includes(extended)) continue;
	const occurrences = source.split(original).length - 1;
	if (occurrences !== 1) {
		throw new Error(`expected one ${name} DTO field block in ${usersPath}, found ${occurrences}`);
	}
	source = source.replace(original, extended);
}

writeFileSync(usersPath, source);
