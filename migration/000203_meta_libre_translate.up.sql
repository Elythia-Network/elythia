-- 翻訳のエンジンの選択と LibreTranslate の設定 (#4505)。列の名前と型は CherryPick と同じにする。
-- CherryPick から移した DB には既にあるので、IF NOT EXISTS で残っている値をそのまま使う。
ALTER TABLE "meta" ADD COLUMN IF NOT EXISTS "translatorType" character varying(1024);
ALTER TABLE "meta" ADD COLUMN IF NOT EXISTS "libreTranslateEndPoint" character varying(1024);
ALTER TABLE "meta" ADD COLUMN IF NOT EXISTS "libreTranslateApiKey" character varying(1024);
