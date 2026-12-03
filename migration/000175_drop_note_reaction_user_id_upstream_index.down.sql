-- 落とした索引を同じ定義で作り直す。TS版から移ったDBは元に戻る。
-- Elythiaで作ったDBでは、元々無かった索引ができる(書き込みと容量が増える)。
-- CONCURRENTLYで書き込みを止めない。
CREATE INDEX CONCURRENTLY IF NOT EXISTS "IDX_13761f64257f40c5636d0ff95e" ON "note_reaction" ("userId");
