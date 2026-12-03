-- 落とした索引を同じ定義で作り直す。Elythiaで作ったDBは元に戻る。
-- TS版から移ったDBでは、
-- 000068が落としていた索引(本家の同じ定義の索引と重なる)ができる(書き込みと容量が増える)。
-- CONCURRENTLYで書き込みを止めない。
CREATE INDEX CONCURRENTLY IF NOT EXISTS "IDX_following_followerId" ON "following" ("followerId");
