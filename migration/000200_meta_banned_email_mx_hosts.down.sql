-- data loss: 受け口のサーバーで拒否する一覧 (meta."bannedEmailMxHosts") は失われる。戻した後は、その一覧による拒否は効かない。
ALTER TABLE "meta" DROP COLUMN IF EXISTS "bannedEmailMxHosts";
