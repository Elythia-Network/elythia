-- #4331:noteの"visibleUserIds"の全体のGIN索引IDX_NOTE_VISIBLE_USER_IDSを落とす。
--
-- 本家と同じ名前の索引で(Elythiaの000124もこの名前で作った)、空の配列の行も持つ。
-- 空でない配列だけの部分索引IDX_note_visibleUserIds_nonempty(先のmigration)に置き換えた。
-- 問い合わせはcardinality("visibleUserIds") > 0を書いているので、
-- こちらは使われない。名前で落とすので、この索引が無いDBでは何もしない。
--
-- 書き込みを止めないよう、CONCURRENTLYで1ファイル1文にする。
DROP INDEX CONCURRENTLY IF EXISTS "IDX_NOTE_VISIBLE_USER_IDS";
