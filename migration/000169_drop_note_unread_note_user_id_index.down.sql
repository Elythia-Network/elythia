-- 落とした索引を同じ定義で作り直す。TS版から移ったDBは元に戻る。
-- Elythiaで作ったDBでは、元々無かった索引ができる(書き込みと容量が増える)。
-- CONCURRENTLYで書き込みを止めない。
CREATE INDEX CONCURRENTLY IF NOT EXISTS "IDX_29e8c1d579af54d4232939f994" ON "note_unread" ("noteUserId");
