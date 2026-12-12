-- #4415: user.emojis を 128 件に切り詰める (本家 2026.12.0 の
-- TruncateUserEmojis1796020350111 と同じ)。
--
-- 名前・自己紹介・補足情報に使った絵文字の名前の一覧。#4399 から、書くときは
-- 128 件までにし、読むときも先頭 128 件に絞っている (model.MaxUserEmojis)。
-- それより前に書いた行と、TS から移した行には 128 件を超えるものが残るので、
-- 本家と同じく、初出順に重複を除いてから 128 件にする。
--
-- 2 回流しても結果は変わらない (128 件以下の行は WHERE で外れる)。TS が書いた
-- 値も書き換えるが、本家の同じ版も同じ書き換えをする。
--
-- **戻せない。** 切り捨てた名前は保存していない (down は no-op)。
UPDATE "user" SET "emojis" = ARRAY(
    SELECT "e" FROM (
        SELECT "e", min("i") AS "i" FROM unnest("user"."emojis") WITH ORDINALITY AS "t"("e", "i") GROUP BY "e"
    ) AS "s" ORDER BY "i" LIMIT 128
) WHERE cardinality("emojis") > 128;
