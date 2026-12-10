package entity

import (
	"encoding/json"
)

// AvatarDecorationLookup resolves avatar decoration ids to their public URL
// (the static asset that the frontend renders on top of an avatar). Returns
// ok=false when the id is not in the catalog (e.g. admin deleted it after
// users装着済み) so the entry can be filtered out — mirrors upstream
// UserEntityService.pack which does .filter(...some(...)) before mapping.
type AvatarDecorationLookup interface {
	LookupURL(id string) (url string, ok bool)
}

// EmojiDecorationLookup resolves a decoration entry that points at a local
// custom emoji instead of the admin-managed catalog (#2975). It must only
// return emojis that are still usable as a decoration — local (host IS NULL)
// and not sensitive — so that flipping `emoji.isSensitive` or deleting the row
// removes the decoration from every profile without a separate cleanup pass.
//
// name は**現在の名前**を返す。保存済みの jsonb は装着した時点の名前を持つが、
// `admin/emoji/update` は名前を変えられるので、そちらを出すと古い名前が残る。
type EmojiDecorationLookup interface {
	LookupEmojiDecoration(emojiID string) (url string, name string, ok bool)
}

// AvatarDecorationItem is the per-entry shape sent to clients. Mirrors
// upstream Misskey's UserEntityService output: {id, angle, flipH, offsetX,
// offsetY, url}. `url` is resolved from the avatar_decoration catalog.
//
// angle / flipH / offsetX / offsetY は upstream UserEntityService が
// `ud.angle || undefined` 等で falsy 値を省くため (#1781)、omitempty で
// 0 / false のとき出力しない (json-schema 上 optional)。id / url は常に出す。
type AvatarDecorationItem struct {
	ID      string  `json:"id"`
	Angle   float64 `json:"angle,omitempty"`
	FlipH   bool    `json:"flipH,omitempty"`
	OffsetX float64 `json:"offsetX,omitempty"`
	OffsetY float64 `json:"offsetY,omitempty"`
	URL     string  `json:"url"`
	// Scale resizes the decoration (#2975). mk-go 独自の additive field で、
	// upstream には無い。**省略は 1 (= upstream と同じ大きさ)** なので、
	// 既定のままの要素には出ない。`MkAvatar` の `.decoration` はアバターの
	// 2 倍の枠に描くため、余白を持たないカスタム絵文字は既定だとアイコンを
	// 覆ってしまう。範囲は 0.1〜1.5 (上限は cheripia に合わせた。#4262)。
	Scale *float64 `json:"scale,omitempty"`
	// Opacity is the decoration's opacity (#4262). cheripia と同じ名前の
	// additive field で、**省略は 1** (既定のままの要素には出ない)。
	Opacity *float64 `json:"opacity,omitempty"`
	// EmojiName is set only for emoji-backed decorations (#2975). mk-go 独自の
	// additive field で、upstream には無い。クライアントは `url` だけで描画
	// できるので、これは「絵文字由来である」ことを伝えるためのもの
	// (設定画面が名前を出し、再編集のときに同じ絵文字を送り直せる)。
	EmojiName string `json:"emojiName,omitempty"`
}

// resolveAvatarDecorations parses the raw `user.avatarDecorations` jsonb bytes
// into enriched items. Entries whose id no longer exists in the catalog are
// silently dropped (TS upstream does the same — a deleted decoration must not
// keep rendering on user profiles). Returns an empty slice (not nil) so the
// JSON output is `[]` rather than `null`, which is what the frontend expects.
func (pkr *Packer) resolveAvatarDecorations(raw []byte) []AvatarDecorationItem {
	out := []AvatarDecorationItem{}
	if len(raw) == 0 {
		return out
	}
	var rows []map[string]any
	if err := json.Unmarshal(raw, &rows); err != nil || len(rows) == 0 {
		return out
	}
	lookup := pkr.get().avatarDecoration
	emojiLookup := pkr.get().emojiDecoration
	for _, r := range rows {
		idVal, _ := r["id"].(string)
		if idVal == "" {
			continue
		}
		item := AvatarDecorationItem{ID: idVal}
		if v, ok := r["angle"].(float64); ok {
			item.Angle = v
		}
		if v, ok := r["flipH"].(bool); ok {
			item.FlipH = v
		}
		if v, ok := r["offsetX"].(float64); ok {
			item.OffsetX = v
		}
		if v, ok := r["offsetY"].(float64); ok {
			item.OffsetY = v
		}
		// **既定 (1) では出さない。** 既存の行は `scale` を持たないので、
		// 無い = 1 として扱う。値が 1 のときも出さないことで、クライアントから
		// 見た shape を「既定なら upstream と同一」に保つ。
		if v, ok := r["scale"].(float64); ok && v != 1 {
			scale := v
			item.Scale = &scale
		}
		if v, ok := r["opacity"].(float64); ok && v != 1 {
			opacity := v
			item.Opacity = &opacity
		}
		// リモートの actor から取り込んだエントリ (#4262) は、相手が送った画像の
		// URL を持つ。catalog を引かず、メディアプロキシで包んで返す (閲覧者の
		// 端末から相手のサーバーへ直接取りに行かせない)。
		if remoteURL, _ := r["remoteUrl"].(string); remoteURL != "" {
			item.URL = pkr.ProxyMediaURL(remoteURL)
			out = append(out, item)
			continue
		}
		// 絵文字由来のエントリ (#2975) は catalog ではなく絵文字側で解決する。
		// **判別子は `emojiName` の有無**で、`id` の意味は変えていない
		// (絵文字由来なら `emoji` 行の id を指す)。
		if storedName, _ := r["emojiName"].(string); storedName != "" {
			if emojiLookup == nil {
				// 未配線では「まだセンシティブでないか」を判断できないので
				// 落とす (fail-closed)。catalog 側と扱いが違うのは、あちらが
				// url を欠くだけなのに対し、こちらは出すこと自体が判断を要する
				// ため。
				continue
			}
			url, name, ok := emojiLookup.LookupEmojiDecoration(idVal)
			if !ok {
				// 削除された / センシティブになった / リモートに変わった絵文字は
				// ここで消える。catalog 由来の silent drop と同じ形。
				continue
			}
			item.URL = url
			// 保存済みの名前ではなく**現在の名前**を出す (rename 追従)。
			item.EmojiName = name
			out = append(out, item)
			continue
		}
		if lookup != nil {
			url, ok := lookup.LookupURL(idVal)
			if !ok {
				// catalog から消えた decoration はクライアント側で render
				// できないので silent drop。upstream TS も同じ filter を行う。
				continue
			}
			item.URL = url
		}
		out = append(out, item)
	}
	return out
}
