-- 落とした索引を同じ定義で作り直す。持っていたDB(Elythiaの名前はElythiaで作ったDB、
-- 本家の名前はTS版から移ったDB)は元に戻る。持っていなかったDBでは、元々無かった
-- 索引ができる。Elythiaの名前と本家の名前の両方のdownを流すと、同じ列に同じ定義の
-- GINが2本並ぶ(書き込みと容量が増える)。CONCURRENTLYで書き込みを止めない。
CREATE INDEX CONCURRENTLY IF NOT EXISTS "IDX_NOTE_MENTIONS" ON "note" USING gin ("mentions");
