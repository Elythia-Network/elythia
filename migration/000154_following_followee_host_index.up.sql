-- #4329:followingのfolloweeHostにindexを張る。
--
-- インスタンスの情報のページの「そのサーバーへのフォロー」(federation/followersと
-- 連合の掃除)は"followeeHost" = ?で引く。indexが無いとfollowingを全部読む
-- (000153と同じ理由)。
--
-- 名前と定義は本家(1000000000000-Init)と同じ。TS版から移ったDBには同じ名前の
-- indexが既にあり、IF NOT EXISTSで何もしない。CONCURRENTLYは1ファイル1文でしか
-- 流せないので、000153と分けた。
CREATE INDEX CONCURRENTLY IF NOT EXISTS "IDX_fcdafee716dfe9c3b5fde90f30" ON "following" ("followeeHost");
