-- #4448: メールアドレスのドメインの受け口のサーバー (MX のホスト名) で、登録と
-- メールアドレスの変更を拒否する一覧 (Elythia独自)。
--
-- 既定は空 (何も拒否しない)。列を足すだけで、TSが書いた値には触れない。TSは
-- 知らない列を読まない。
ALTER TABLE "meta" ADD COLUMN IF NOT EXISTS "bannedEmailMxHosts" varchar(1024)[] NOT NULL DEFAULT '{}';
