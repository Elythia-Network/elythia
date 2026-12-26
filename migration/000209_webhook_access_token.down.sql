-- data loss: webhookを作ったアクセストークンの記録が消える。上げ直しても戻らず、
-- それまでに作られたwebhookは、連携を解除しても無効にならない。
ALTER TABLE "webhook" DROP COLUMN IF EXISTS "accessTokenId";
