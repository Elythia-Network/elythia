-- #4333:ハッシュタグを使った利用者の一覧を、hashtagの行の配列から別の表hashtag_userへ移す。
--
-- 本家と同じ設計では、hashtagの行が利用者のIDを配列(mentionedUserIdsなど6本)で持ち、
-- 新しい利用者が来るたびに配列を丸ごと書き直していた。利用者がN人いるタグでは1回の
-- 書き込みがNに比例し、タグの生涯ではNの2乗に比例する(試験データで、利用者2万人の
-- タグに新しい利用者が1人来るたびにWALが268KB、16.3ms)。その間ずっとタグの行を握るので、
-- 同じタグの処理がその長さで順番待ちになっていた。配列は「同じ利用者を二度数えない」
-- ためだけにあり、APIが返すのは数の列だけ。
--
-- 新しい表は、主キー(hashtagName, kind, userId)で重複を防ぐ。記録は1行のINSERT ... ON
-- CONFLICT DO NOTHINGで、1行入ったときだけ数の列を1増やす(internal/repository/hashtag.go)。
-- kindは0がノートで使った(mentioned)、1がプロフィールに書いた(attached)。isLocalは
-- ローカルの数とリモートの数のどちらに数えたか(配列のmentionedLocalUserIdsなどに入って
-- いたか)。
--
-- hashtagの名前を外部キーで参照する。記録の途中でhashtagの行が消されても(保守の処理
-- hashtag_mentions_backfillなど)、外部キーの確認がその行を押さえるので、数と一覧が
-- ずれない。行を消すと一覧も消える(CASCADE)。名前の一意の索引は、Elythiaで作ったDB
-- (IDX_hashtag_name)にもTS版から移ったDB(本家の索引)にもある。
--
-- 既存の配列から移す(1回だけ。行数は配列の要素の総数)。配列の列は残し、以後は書かない。
-- 数の列は書き換えない。TS版へ戻すと、配列は移した時点で止まっているので、本家がその後に
-- 来た利用者をもう一度数え、数が膨らむ(docs/migration-from-ts.mdの「戻らなくなったもの」)。
CREATE TABLE IF NOT EXISTS "hashtag_user" (
    "hashtagName" varchar(128) NOT NULL,
    "kind" smallint NOT NULL,
    "userId" varchar(32) NOT NULL,
    "isLocal" boolean NOT NULL,
    PRIMARY KEY ("hashtagName", "kind", "userId")
);

INSERT INTO "hashtag_user" ("hashtagName", "kind", "userId", "isLocal")
SELECT h."name", 0, u.id, COALESCE(u.id = ANY(h."mentionedLocalUserIds"), false)
FROM "hashtag" h CROSS JOIN LATERAL unnest(h."mentionedUserIds") AS u(id)
WHERE u.id IS NOT NULL
UNION
SELECT h."name", 1, u.id, COALESCE(u.id = ANY(h."attachedLocalUserIds"), false)
FROM "hashtag" h CROSS JOIN LATERAL unnest(h."attachedUserIds") AS u(id)
WHERE u.id IS NOT NULL
ON CONFLICT DO NOTHING;

-- 外部キーは移した後に張る。先に張ると、移す行の数だけ親の行を確かめるため(張るときの
-- 確かめは1回の結合で済む)。同じschemaへ流し直しても落ちないよう、先に落としてから張る。
ALTER TABLE "hashtag_user" DROP CONSTRAINT IF EXISTS "FK_hashtag_user_hashtagName";
ALTER TABLE "hashtag_user" ADD CONSTRAINT "FK_hashtag_user_hashtagName"
    FOREIGN KEY ("hashtagName") REFERENCES "hashtag" ("name") ON DELETE CASCADE ON UPDATE CASCADE;
