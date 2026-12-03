-- TS版から移ったDBでは、本家が作った同じ名前のindexも落とす
-- (000127のdownと同じ扱い。TS版へ戻すことは保証していない、#3191)。
-- CONCURRENTLYで作ったindexはCONCURRENTLYでdropして書き込みを止めない。
DROP INDEX CONCURRENTLY IF EXISTS "IDX_4ccd2239268ebbd1b35e318754";
