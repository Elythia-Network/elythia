-- data loss: 翻訳のエンジンの選択と、LibreTranslate の接続先・APIキーは失われる。戻した後は DeepL だけで
-- 翻訳する。CherryPick から移した DB では、CherryPick が書いた値も一緒に消える。
ALTER TABLE "meta" DROP COLUMN IF EXISTS "libreTranslateApiKey";
ALTER TABLE "meta" DROP COLUMN IF EXISTS "libreTranslateEndPoint";
ALTER TABLE "meta" DROP COLUMN IF EXISTS "translatorType";
