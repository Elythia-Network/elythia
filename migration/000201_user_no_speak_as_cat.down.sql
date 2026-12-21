-- data loss: 「にゃ」化しない設定 (user."noSpeakAsCat") は失われる。戻した後は、猫にしている利用者の投稿はすべて「にゃ」化される。
ALTER TABLE "user" DROP COLUMN IF EXISTS "noSpeakAsCat";
