-- Elythia が作ったシステムアカウントを、利用者の一覧 (/api/users) に出さない (#4574)。
--
-- 本家は isExplorable = false で作る。Elythia も false を渡していたが、列の既定値が
-- true で、GORM がゼロ値を INSERT から外すので、行は true になっていた。
--
-- 対象は、名前が `<種類>.actor` の Elythia が作った行だけ。TS 版が作った行
-- (`system.<種類>`) は元から false。TS 版が proxy として引き継いだ普通のアカウントは、
-- 本人の設定なので触らない。

UPDATE "user" SET "isExplorable" = false
FROM "system_account" sa
WHERE sa."userId" = "user"."id"
  AND "user"."host" IS NULL
  AND "user"."usernameLower" = sa."type"::text || '.actor'
  AND "user"."isExplorable";
