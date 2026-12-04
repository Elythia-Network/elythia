-- #4331:noteの"mentions"の全体のGIN索引IDX_note_mentionsを落とす。
--
-- Elythiaの名前の索引で、空の配列の行も持つ。
-- 空でない配列だけの部分索引IDX_note_mentions_nonempty(先のmigration)に置き換えた。
-- 問い合わせはcardinality("mentions") > 0を書いているので、
-- こちらは使われない。名前で落とすので、この索引が無いDBでは何もしない。
--
-- 書き込みを止めないよう、CONCURRENTLYで1ファイル1文にする。
DROP INDEX CONCURRENTLY IF EXISTS "IDX_note_mentions";
