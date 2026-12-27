-- #4612: channel.color を #rrggbb にそろえる (本家 2026.12.1 の
-- NormalizeChannelColor1797747921883 と同じ)。
--
-- 今の API は #rgb か #rrggbb だけを受けるが、それより前は 1〜16 文字なら何でも
-- 保存できた。#rgb は #rrggbb に展開し、色として読めない値は #000000 にする。
-- 2 回流しても結果は変わらない。
--
-- **戻せない。** 元の値は保存していない (down は no-op)。
UPDATE "channel" SET "color" = '#' || repeat(substr("color", 2, 1), 2) || repeat(substr("color", 3, 1), 2) || repeat(substr("color", 4, 1), 2) WHERE "color" ~ '^#[0-9a-fA-F]{3}$';
UPDATE "channel" SET "color" = '#000000' WHERE "color" !~ '^#[0-9a-fA-F]{6}$';
