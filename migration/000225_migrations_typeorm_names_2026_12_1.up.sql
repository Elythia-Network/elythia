-- #4612: 本家 2026.12.1 で増えた TypeORM migration 2 件を、migrations テーブルへ
-- seed する。形は 000197 と同じ (000067 / 000135 / 000149 / 000197 は書き換えない)。
--
-- seed が漏れると、Elythia で動かした DB に本家を繋ぎ直したときに TypeORM が
-- その migration を未実行と判定して再実行する (#2244)。**seed する前に、対応する
-- 処理が Elythia 側にも入っていることを確認済み**:
--
--   NormalizeChannelColor1797747921883
--       → 000223 が channel.color を同じ規則で書き換え済み
--   ClearUsedTwoFactorTempSecret1798002906405
--       → 000224 が user_profile.twoFactorTempSecret を同じ条件で消去済み
--
-- name 一致で存在確認するので、本家が既に書いた行は二重挿入しない。
INSERT INTO "migrations" ("timestamp", "name")
SELECT v.ts, v.n FROM (VALUES
    (1797747921883::bigint, 'NormalizeChannelColor1797747921883'),
    (1798002906405::bigint, 'ClearUsedTwoFactorTempSecret1798002906405')
) AS v(ts, n)
WHERE NOT EXISTS (SELECT 1 FROM "migrations" m WHERE m."name" = v.n);
