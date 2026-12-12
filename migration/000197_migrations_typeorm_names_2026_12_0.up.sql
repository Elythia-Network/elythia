-- #4415: 本家 2026.12.0 で増えた TypeORM migration 1 件を、migrations テーブルへ
-- seed する。形は 000067 の末尾の INSERT と同じ (000067 / 000135 / 000149 は書き換えない)。
--
-- seed が漏れると、Elythia で動かした DB に本家を繋ぎ直したときに TypeORM が
-- その migration を未実行と判定して再実行する (#2244)。**seed する前に、対応する
-- 処理が Elythia 側にも入っていることを確認済み** (入っていないまま seed すると TS が
-- skip して、切り詰められていない行が残る):
--
--   TruncateUserEmojis1796020350111
--       → 000196 が user.emojis を同じ規則 (初出順に重複を除いてから 128 件、
--         cardinality が 128 を超える行だけ) で切り詰め済み
--
-- name 一致で存在確認するので、本家が既に書いた行は二重挿入しない。
INSERT INTO "migrations" ("timestamp", "name")
SELECT v.ts, v.n FROM (VALUES
    (1796020350111::bigint, 'TruncateUserEmojis1796020350111')
) AS v(ts, n)
WHERE NOT EXISTS (SELECT 1 FROM "migrations" m WHERE m."name" = v.n);
