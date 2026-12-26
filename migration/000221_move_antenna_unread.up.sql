-- antenna_note_unreadの未読をantenna_unreadへ移し、元の行を消す(#4583)。
--
-- 元の表の行は多いことがあるので、全部を読んで重複を除くのではなく、アンテナごとに
-- 1行でもあるかを("userId", "antennaId", "noteId")の一意の索引で確かめる。
--
-- 旧版を動かしたまま流すと、2つの文の間と流した後に旧版が書いた未読は、印にならずに
-- 失われる。次に届いたノートで未読が付くので、受け入れる。
--
-- **このDELETEは戻せない。** 失うのは「どのノートが未読か」で、読む処理は無い。
-- 表と索引は残す(落とすかは後のリリースで決める)。TRUNCATEにしない理由は000152と同じ
-- (ACCESS EXCLUSIVEを取り、長い読み取りの後ろにnote・antenna・userの削除を並ばせる)。
INSERT INTO "antenna_unread" ("antennaId", "userId")
SELECT a."id", a."userId"
FROM "antenna" a
CROSS JOIN LATERAL (
    SELECT 1 FROM "antenna_note_unread" u
    WHERE u."userId" = a."userId" AND u."antennaId" = a."id"
    LIMIT 1
) unread
ON CONFLICT DO NOTHING;

DELETE FROM "antenna_note_unread";
