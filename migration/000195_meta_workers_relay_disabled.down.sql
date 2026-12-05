-- data loss: 中継Workerを止めているか (meta."workersRelayDisabled") は失われる。戻した後は中継Workerを使う。
ALTER TABLE "meta" DROP COLUMN IF EXISTS "workersRelayDisabled";
