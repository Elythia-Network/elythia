-- #4358:管理画面から中継Worker(#4304)を止めているか (Elythia独自)。
--
-- trueの間、外向きの要求は中継Workerを飛ばして次の経路(フォワードプロキシ)を使う。中継を
-- 経路に入れるかどうか自体は設定ファイルの`proxies`で決まり、この列はその上での一時的な
-- 停止だけを表す。列を足すだけで、TSが書いた値には触れない。TSは知らない列を読まない。
ALTER TABLE "meta" ADD COLUMN IF NOT EXISTS "workersRelayDisabled" boolean NOT NULL DEFAULT false;
