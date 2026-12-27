-- #4612: 使い終わった 2 要素認証の仮の秘密を消す (本家 2026.12.1 の
-- ClearUsedTwoFactorTempSecret1798002906405 と同じ)。
--
-- 本家は設定を終えた後も仮の秘密を残していて、無効化しても消えなかった。
-- 2 要素認証が無効のまま設定の途中だった人は、設定をやり直すことになる。
--
-- **戻せない。** 消した値は保存していない (down は no-op)。
UPDATE "user_profile" SET "twoFactorTempSecret" = NULL WHERE "twoFactorTempSecret" IS NOT NULL AND ("twoFactorEnabled" = false OR "twoFactorTempSecret" = "twoFactorSecret");
