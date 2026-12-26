-- TS版から移ったDBでは、本家が作った同じ名前の索引も落とす
-- (000142のdownと同じ扱い。TS版へ戻すことは保証していない、#3191)。
-- CONCURRENTLYで作った索引はCONCURRENTLYで落として書き込みを止めない。
DROP INDEX CONCURRENTLY IF EXISTS "IDX_bf3a053c07d9fb5d87317c56ee";
