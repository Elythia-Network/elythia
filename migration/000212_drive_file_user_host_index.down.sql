-- TS版から移ったDBでは、本家が作った同じ名前の索引も落とす
-- (000142のdownと同じ扱い。TS版へ戻すことは保証していない、#3191)。
-- CONCURRENTLYで作った索引はCONCURRENTLYで落として書き込みを止めない。
DROP INDEX CONCURRENTLY IF EXISTS "IDX_92779627994ac79277f070c91e";
