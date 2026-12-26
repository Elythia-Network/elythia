-- webhookに、作ったときのアクセストークンのidを持たせる。
--
-- トークンを失効させるときに、そのトークンで作られたwebhookを無効にするために使う
-- (internal/api/i/apps.goのRevokeToken)。
--
-- ログインのトークンで作ったものと、これより前に作られたものはNULLで、失効の対象に
-- ならない。access_tokenへの外部キーは張らない。トークンの行は失効のときに消える。
ALTER TABLE "webhook" ADD COLUMN IF NOT EXISTS "accessTokenId" varchar(32);
