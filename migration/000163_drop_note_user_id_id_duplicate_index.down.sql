-- 落とした索引を同じ定義で作り直す。TS版から移ったDBは元に戻る。
-- Elythiaで作ったDBでは、
-- 000083の索引と同じ定義の索引がもう1本できる(書き込みと容量が増える)。
-- CONCURRENTLYで書き込みを止めない。
CREATE INDEX CONCURRENTLY IF NOT EXISTS "IDX_a6f649630f55af3888e5a42919" ON "note" ("userId", "id" DESC);
