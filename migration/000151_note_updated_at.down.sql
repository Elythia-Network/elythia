-- data loss: ノートの編集日時が失われる。CherryPick から移した DB では、CherryPick が
-- 作った列と、CherryPick での編集日時も消える。ノートの本文は編集後のまま残る。
ALTER TABLE "note" DROP COLUMN IF EXISTS "updatedAt";
