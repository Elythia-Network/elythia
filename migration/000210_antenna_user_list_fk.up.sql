-- antenna.userListId に、本家と同じ user_list への外部キーを張る (#4574)。
--
-- 本家 (1579977526288-v12-5) は
--   FK_709d7d32053d0dd7620f678eeb9  userListId -> user_list(id)  ON DELETE CASCADE
-- を持つ。000007 は列だけを作っていたので、リストを消すと、それを受信元にした
-- アンテナが、消えたリストの id を持ったまま残っていた (何も受信しない)。
--
-- **TS 版から引き継いだ DB には同じ名前の制約が既にある** (000007 は
-- CREATE TABLE IF NOT EXISTS なので、列だけの定義は当たらない)。その場合は張らない。
-- 制約があれば消えたリストの id は残りえないので、下の DELETE と UPDATE も当たらない。
--
-- **張る前に、無いリストを指す行を片付ける。** 残すと ADD CONSTRAINT の検証で失敗し、
-- migration が dirty のまま止まって起動できなくなる。受信元がリストのアンテナは、
-- 外部キーがあればリストと一緒に消えていた行なので消す。受信元がリストでない
-- アンテナはその id を使わずに動いているので、消さずに id だけを外す。空文字の id は
-- リストを消した跡ではないので、同じく id だけを外す。

--
-- 片付けてから張るまでの間に、動いている旧版がリストを消すと検証に失敗するので、
-- ADD CONSTRAINT が取るのと同じ強さの lock を先に取る。

LOCK TABLE "user_list", "antenna" IN SHARE ROW EXCLUSIVE MODE;

DELETE FROM "antenna"
WHERE "src" = 'list'
  AND "userListId" <> ''
  AND NOT EXISTS (SELECT 1 FROM "user_list" l WHERE l."id" = "antenna"."userListId");

UPDATE "antenna" SET "userListId" = NULL
WHERE "userListId" IS NOT NULL
  AND NOT EXISTS (SELECT 1 FROM "user_list" l WHERE l."id" = "antenna"."userListId");

DO $$
BEGIN
    -- conrelid で引くので、名前の検索は今の schema の表に限られる
    -- (pg_constraint は全 schema の行を返す。#2777)。
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = '"antenna"'::regclass
          AND conname = 'FK_709d7d32053d0dd7620f678eeb9'
    ) THEN
        ALTER TABLE "antenna"
            ADD CONSTRAINT "FK_709d7d32053d0dd7620f678eeb9"
            FOREIGN KEY ("userListId") REFERENCES "user_list"("id") ON DELETE CASCADE ON UPDATE NO ACTION;
    END IF;
END
$$;
