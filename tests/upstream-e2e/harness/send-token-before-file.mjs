import { readFileSync, writeFileSync } from 'node:fs';

const utilsPath = process.argv[2];
if (!utilsPath) {
	throw new Error('usage: node send-token-before-file.mjs <upstream test/utils.ts>');
}

let source = readFileSync(utilsPath, 'utf8');

// 本家の uploadFile は、認証のトークン (i) をファイルの後に送る。Elythia は本家の次の版と
// 同じく、ファイルより前の i だけを認証に使うので、送る順を本家の次の版の形に揃える。
// 本家が直した版を取り込んだら、新しい形が既にあるので何もしない。形が見つからなければ落とす
// (黙って何もしないと、古い順のまま流れて検査の意味が変わる)。
const auth = '\tconst headers: Record<string, string> = {};\n'
	+ '\tif (user?.bearer) {\n'
	+ '\t\theaders.Authorization = `Bearer ${user.token}`;\n'
	+ '\t} else if (user) {\n'
	+ '\t\tformData.append(\'i\', user.token);\n'
	+ '\t}\n\n';
const fileStart = '\tconst formData = new FormData();\n\tformData.append(\n\t\t\'file\',\n';
const reordered = '\tconst formData = new FormData();\n' + auth + '\tformData.append(\n\t\t\'file\',\n';

if (!source.includes(reordered)) {
	const authCount = source.split(auth).length - 1;
	const fileCount = source.split(fileStart).length - 1;
	if (authCount !== 1 || fileCount !== 1 || source.indexOf(auth) < source.indexOf(fileStart)) {
		throw new Error(`expected one uploadFile with the token after the file in ${utilsPath} (auth ${authCount}, file ${fileCount})`);
	}
	source = source.replace(auth, '').replace(fileStart, reordered);
	writeFileSync(utilsPath, source);
}
