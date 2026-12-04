-- 落とした索引を同じ定義で作り直す。この名前の索引は、Elythiaで作ったDB(000124)にも
-- TS版から移ったDBにもあったので、どちらも元に戻る。CONCURRENTLYで書き込みを止めない。
CREATE INDEX CONCURRENTLY IF NOT EXISTS "IDX_NOTE_VISIBLE_USER_IDS" ON "note" USING gin ("visibleUserIds");
